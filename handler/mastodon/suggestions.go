package mastodon

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Suggestion list sizes, as Mastodon uses them
const (
	suggestionsDefault = 40
	suggestionsMax     = 80

	// suggestionsSlack is how many extra candidates are computed, so that an account found to be a bot when its
	// actor is loaded can be replaced without leaving the list short
	suggestionsSlack = 10

	// suggestionsMaxOffset is the furthest a client may page.  The service reads at most a few hundred
	// candidates of each kind, so nothing lies past it.
	suggestionsMaxOffset = 1000
)

// suggestionEntity is Mastodon's Suggestion entity, with Emissary's extension.  toot's object.Suggestion has
// only `source` and `account`, so /api/v2/suggestions is served here rather than through toot.
// https://docs.joinmastodon.org/entities/Suggestion/
type suggestionEntity struct {
	Source   string               `json:"source"`             // Deprecated in Mastodon 4.3, still read by older clients: staff | past_interactions | global
	Sources  []string             `json:"sources"`            // Mastodon 4.3+: only Mastodon's five values, never null
	Account  object.Account       `json:"account"`            // The suggested account
	Emissary *suggestionExtension `json:"emissary,omitempty"` // Reasons Mastodon has no value for, present only when there is one
}

// suggestionExtension carries the reasons Mastodon's `sources` cannot name.  A client that does not know it
// ignores it; a value in `sources` that a client does not know can fail the whole response.  Each list is
// left out when empty, so an account that only publications recommend is sent exactly as before interests.
type suggestionExtension struct {
	RecommendedBy    []object.Account `json:"recommended_by,omitempty"`    // The publications the User follows or subscribes to that recommend this account, at most five
	Interests        []string         `json:"interests,omitempty"`         // The hashtags the User follows whose topic this account features (the same tag or a synonym), in the User's spelling, without "#" (only with include_interests=true)
	RelatedInterests []string         `json:"related_interests,omitempty"` // The hashtags the User follows whose topic is only related to one this account features (only with include_interests=true)
	Topics           []string         `json:"topics,omitempty"`            // The topics (model.CanonicalTopic) through which `interests` matched, such as "ai" for a followed #MachineLearning
	Languages        []string         `json:"languages,omitempty"`         // The languages this account writes in, when known (only with include_interests=true or languages=)
	LanguageMatch    string           `json:"language_match,omitempty"`    // "match" or "other": whether it writes in one of the reader's languages, when both are known (only with include_interests=true or languages=)
	FeaturedIn       int              `json:"featured_in,omitempty"`       // How many public publications' Recommends lists on this server include this account (only with include_interests=true)
	PinnedPosts      int              `json:"pinned_posts,omitempty"`      // How many posts it pins, when known (only with include_interests=true)
	ListedIn         int              `json:"listed_in,omitempty"`         // How many directories and discovery lists, other than FediDB's, list it (only with include_interests=true)
	OptedIn          bool             `json:"opted_in,omitempty"`          // TRUE when it publishes both discoverable and indexable as TRUE (only with include_interests=true)
	Reason           string           `json:"reason,omitempty"`            // A plain-text sentence, such as "Recommended by The Slow Hour" or "Based on your interest in #writing"; absent when only languages are sent
}

// suggestionsIncludeInterests reads the "include_interests" parameter, which Qwerty's apps send to receive
// accounts suggested only for the hashtags the User follows.  Mastodon defines no value for that reason, so a
// client that does not ask never receives one.
func suggestionsIncludeInterests(value string) bool {

	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "1", "on":
		return true
	}

	return false
}

// GetSuggestionsV2 serves Mastodon's follow suggestions, each with the reasons it is suggested.  It is not in
// toot, whose Suggestion has no `sources`, so it reads its own Bearer token through the same Authorizer and
// requires the same scope that Mastodon does (read, or read:accounts).  `include_interests=true` (Emissary's
// own parameter) adds the accounts suggested only for the hashtags the User follows, with `sources: []`.
// https://docs.joinmastodon.org/methods/suggestions/#v2
func GetSuggestionsV2(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetSuggestionsV2"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasSuggestionsScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		if hasInvalidLanguages(ctx.QueryParams()) {
			return answerInvalidLanguages(ctx)
		}

		includeInterests := suggestionsIncludeInterests(ctx.QueryParam("include_interests"))
		suggestions, err := loadSuggestions(serverFactory, ctx.Request(), auth, ctx.QueryParam("offset"), ctx.QueryParam("limit"), includeInterests)

		if err != nil {
			return derp.Wrap(err, location, "Loading suggestions")
		}

		return ctx.JSON(http.StatusOK, suggestions)
	}
}

// GetSuggestionsV1 serves Mastodon's deprecated v1 follow suggestions: the same accounts as v2, as a plain list.
// It never includes an account suggested only for the User's interests, because it has no way to say why.
// https://docs.joinmastodon.org/methods/suggestions/#v1
func GetSuggestionsV1(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetSuggestionsV1"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasSuggestionsScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		if hasInvalidLanguages(ctx.QueryParams()) {
			return answerInvalidLanguages(ctx)
		}

		suggestions, err := loadSuggestions(serverFactory, ctx.Request(), auth, ctx.QueryParam("offset"), ctx.QueryParam("limit"), false)

		if err != nil {
			return derp.Wrap(err, location, "Loading suggestions")
		}

		accounts := make([]object.Account, 0, len(suggestions))

		for _, suggestion := range suggestions {
			accounts = append(accounts, suggestion.Account)
		}

		return ctx.JSON(http.StatusOK, accounts)
	}
}

// DeleteSuggestion dismisses a suggested account, so it is never suggested to this User again.  It is served
// here rather than through toot, because toot names `read` as its scope, and Mastodon requires `write` or
// `write:accounts` (and a User) for every suggestions action but the list.  It always answers 200 `{}`, as
// Mastodon does, even for an account ID nobody knows.
// https://docs.joinmastodon.org/methods/suggestions/#remove
func DeleteSuggestion(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.DeleteSuggestion"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		// RULE: Only a User can dismiss a suggestion, only their own, and only with a token that may write
		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasDismissScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		factory, err := serverFactory.ByHostname(serverFactory.Hostname(ctx.Request()))

		if err != nil {
			return derp.Wrap(err, location, "Unrecognized Domain")
		}

		session, cancel, err := factory.Session(time.Minute)

		if err != nil {
			return derp.Wrap(err, location, "Creating session")
		}

		defer cancel()

		// An ID that names no account, or no web address, dismisses nothing, and still succeeds
		actorURL, err := resolveAccountURL(factory, session, ctx.Param("account_id"))

		if (err != nil) || !isDismissableURL(actorURL) {
			return ctx.JSON(http.StatusOK, struct{}{})
		}

		// RULE: A failed write is reported, and the client still gets Mastodon's answer
		if err := factory.Suggestion().Dismiss(session, auth.UserID, actorURL); err != nil {
			derp.Report(derp.Wrap(err, location, "Dismissing suggestion", auth.UserID))
		}

		return ctx.JSON(http.StatusOK, struct{}{})
	}
}

/******************************************
 * Helpers
 ******************************************/

// setSuggestionsCORS lets a browser client read every answer, errors included, as toot-echo does for its own
// routes.  Bearer tokens (not cookies) carry authorization here, so a wildcard origin exposes no session.
func setSuggestionsCORS(ctx echo.Context) {
	ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")
}

// answerSuggestionsRefusal answers a refused request (401, 403, or 422) directly, in Mastodon's JSON error
// shape, without reporting it: a client with the wrong token is not a defect, and reporting every one would
// fill the error log.  Anything else (a database failure in the Authorizer) is returned, and reported.
func answerSuggestionsRefusal(ctx echo.Context, err error, location string) error {

	switch code := derp.ErrorCode(err); code {

	case http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity:
		return ctx.JSON(code, map[string]string{"error": derp.RootMessage(err)})
	}

	return derp.Wrap(err, location, "Authorizing request")
}

// authorizeSuggestions checks the request's Bearer token as toot-echo does for its own routes: through the
// same Authorizer (signature, expiry, and a live OAuth grant), then the scope, then that a User holds it.  A
// request with no Bearer token is refused before anything else is read.
func authorizeSuggestions(serverFactory *server.Factory, request *http.Request, hasScope func([]string) bool) (model.Authorization, error) {

	const location = "handler.mastodon.authorizeSuggestions"

	header := request.Header.Get("Authorization")

	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return model.Authorization{}, derp.Unauthorized(location, "The access token is invalid")
	}

	auth, err := Authorizer(serverFactory)(request)

	if err != nil {
		return model.Authorization{}, derp.Wrap(err, location, "Authorizing request")
	}

	return checkSuggestionsAuthorization(auth, hasScope)
}

// checkSuggestionsAuthorization refuses a token without the scope (403), and one held by no User, such as an
// application token (422), as Mastodon's require_user! does
func checkSuggestionsAuthorization(auth model.Authorization, hasScope func([]string) bool) (model.Authorization, error) {

	const location = "handler.mastodon.checkSuggestionsAuthorization"

	if !hasScope(auth.Scopes()) {
		return model.Authorization{}, derp.Forbidden(location, "This action is outside the authorized scopes")
	}

	// RULE: Suggestions are for a User, never for an application token alone
	if auth.UserID.IsZero() {
		return model.Authorization{}, derp.Forbidden(location, "This method requires an authenticated user", derp.WithCode(http.StatusUnprocessableEntity))
	}

	return auth, nil
}

// hasSuggestionsScope returns TRUE when the token carries `read` or `read:accounts`, which are the scopes
// Mastodon's suggestions list accepts
func hasSuggestionsScope(scopes []string) bool {

	for _, scope := range scopes {
		if (scope == "read") || (scope == "read:accounts") {
			return true
		}
	}

	return false
}

// hasDismissScope returns TRUE when the token carries `write` or `write:accounts`, which are the scopes
// Mastodon's dismissal accepts (Api::V1::SuggestionsController, doorkeeper_authorize! :write, :'write:accounts')
func hasDismissScope(scopes []string) bool {

	for _, scope := range scopes {
		if (scope == "write") || (scope == "write:accounts") {
			return true
		}
	}

	return false
}

// suggestionsMaxURL is the longest actor URL a dismissal records
const suggestionsMaxURL = 2048

// isDismissableURL returns TRUE for an actor URL a dismissal may record: an absolute http or https URL with a
// host, of reasonable length.  Anything else could never match a suggestion, so storing it is only waste.
func isDismissableURL(value string) bool {

	if (value == "") || (len(value) > suggestionsMaxURL) {
		return false
	}

	parsed, err := url.Parse(value)

	if err != nil {
		return false
	}

	return ((parsed.Scheme == "https") || (parsed.Scheme == "http")) && (parsed.Host != "") && (parsed.User == nil)
}

// suggestionsLimit reads the "limit" parameter, keeping it within Mastodon's bounds (default 40, at most 80)
func suggestionsLimit(value string) int {

	limit, err := strconv.Atoi(value)

	if err != nil || limit <= 0 {
		return suggestionsDefault
	}

	return min(limit, suggestionsMax)
}

// suggestionsOffset reads the "offset" parameter: a count of suggestions to skip, zero when absent or invalid.
// The second value is FALSE past suggestionsMaxOffset, where the list has certainly ended.
func suggestionsOffset(value string) (int, bool) {

	offset, err := strconv.Atoi(value)

	if err != nil || offset <= 0 {
		return 0, true
	}

	if offset > suggestionsMaxOffset {
		return 0, false
	}

	return offset, true
}

// loadSuggestions returns the authorized User's suggestions, skipping `offset` of them and returning at most
// `limit`.  Remote accounts cost a request each to describe, so only as many candidates as the page needs are
// described at first, and more only when some turn out to be bots.  Without includeInterests, no interest is
// read and none is sent, so the answer is what it was before interests existed.
func loadSuggestions(serverFactory *server.Factory, request *http.Request, auth model.Authorization, offsetParam string, limitParam string, includeInterests bool) ([]suggestionEntity, error) {

	const location = "handler.mastodon.loadSuggestions"

	limit := suggestionsLimit(limitParam)
	offset, inRange := suggestionsOffset(offsetParam)

	if !inRange {
		return []suggestionEntity{}, nil
	}

	factory, err := serverFactory.ByHostname(serverFactory.Hostname(request))

	if err != nil {
		return nil, derp.Wrap(err, location, "Unrecognized Domain")
	}

	session, cancel, err := factory.Session(time.Minute)

	if err != nil {
		return nil, derp.Wrap(err, location, "Creating session")
	}

	defer cancel()

	user := model.NewUser()

	if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
		return nil, derp.Wrap(err, location, "Loading User", auth.UserID)
	}

	// The reader's languages rank the list; a `languages` parameter narrows it to them
	languages, languagesRequested := languageFilterFor(factory, session, &user, request)

	list, err := factory.Suggestion().Query(session, &user, offset+limit+suggestionsSlack, time.Now(), includeInterests, languages)

	if err != nil {
		return nil, derp.Wrap(err, location, "Computing suggestions", auth.UserID)
	}

	// RULE: An account suggested only for the User's interests has no value Mastodon defines, so it reaches only
	// a client that asked for it.  Query reads no interest without the flag; this keeps that true here too.
	list.Candidates = suggestionsForClient(list.Candidates, includeInterests)

	// RULE: Languages travel in the extension only to a client that asked for Emissary's extras, so a stock
	// client's answer keeps its shape (its order is still ranked by the User's languages)
	if !includeInterests && !languagesRequested {
		list.Candidates = suggestionsWithoutLanguages(list.Candidates)
	}

	pending := list.Candidates[min(offset, len(list.Candidates)):]

	return describeSuggestions(pending, limit, func(batch []model.SuggestionCandidate) (map[string]object.Account, map[primitive.ObjectID]object.Account) {
		subset := list
		subset.Candidates = batch
		return suggestionAccounts(factory, session, auth, subset), suggestionPublicationAccounts(factory, session, auth, subset)
	}), nil
}

// suggestionsDescribeRounds bounds how many times describeSuggestions tops a page up
const suggestionsDescribeRounds = 3

// describeSuggestions describes the candidates in order until `limit` suggestions are built.  The first round
// describes exactly `limit` candidates; each later round describes only as many as were dropped, so a page
// with no bots costs no request beyond its own accounts.
func describeSuggestions(pending []model.SuggestionCandidate, limit int, describe func([]model.SuggestionCandidate) (map[string]object.Account, map[primitive.ObjectID]object.Account)) []suggestionEntity {

	// RULE: limit comes from the request; keep it within Mastodon's bounds before sizing anything with it
	if limit > suggestionsMax {
		limit = suggestionsMax
	}

	if limit < 0 {
		limit = 0
	}

	// The capacity is the constant page maximum, never a number from the request
	result := make([]suggestionEntity, 0, suggestionsMax)

	for round := 0; (round < suggestionsDescribeRounds) && (len(result) < limit) && (len(pending) > 0); round++ {

		want := limit - len(result)
		batch := pending[:min(want, len(pending))]
		pending = pending[len(batch):]

		accounts, publications := describe(batch)
		result = append(result, buildSuggestions(batch, accounts, publications, want)...)
	}

	return result
}

// suggestionAccounts describes every candidate as a Mastodon Account, keyed by actor id.  A local account comes
// from its User; a remote one is loaded through the User's own ActivityStream client, and one that cannot be
// loaded is described from its URL alone, so an unreachable server never fails the list.
func suggestionAccounts(factory *service.Factory, session data.Session, auth model.Authorization, list service.SuggestionList) map[string]object.Account {

	result := make(map[string]object.Account, len(list.Candidates))
	remoteURLs := make([]string, 0, len(list.Candidates))

	for _, candidate := range list.Candidates {

		if candidate.IsLocal() {
			if user, exists := list.Users[candidate.LocalUserID]; exists {
				result[candidate.ActorID] = tootUser(factory, session, auth, &user)
			}
			continue
		}

		remoteURLs = append(remoteURLs, candidate.ActorID)
	}

	client := factory.ActivityStream().UserClient(auth.UserID)

	for index, account := range loadRemoteAccounts(client, factory, session, remoteURLs) {
		result[remoteURLs[index]] = account
	}

	return result
}

// suggestionPublicationAccounts describes each publication named in any candidate's RecommendedBy (at most
// model.SuggestionRecommendedByMax per candidate), once each
func suggestionPublicationAccounts(factory *service.Factory, session data.Session, auth model.Authorization, list service.SuggestionList) map[primitive.ObjectID]object.Account {

	result := make(map[primitive.ObjectID]object.Account)

	for _, candidate := range list.Candidates {

		for index, publicationID := range candidate.RecommendedBy {

			if index >= model.SuggestionRecommendedByMax {
				break
			}

			if _, done := result[publicationID]; done {
				continue
			}

			if publication, exists := list.Publications[publicationID]; exists {
				result[publicationID] = publication.Toot(factory.Host())
			}
		}
	}

	return result
}

// buildSuggestions turns the ordered candidates into Mastodon Suggestions, at most `limit` of them.  A candidate
// with no Account, or whose Account turns out to be a bot, is left out.  `sources` holds only Mastodon's own
// values: a publication's recommendation is a person's pick, so it is sent as `featured` (and `source: "staff"`),
// and the publications themselves travel in the `emissary` extension.
func buildSuggestions(candidates []model.SuggestionCandidate, accounts map[string]object.Account, publications map[primitive.ObjectID]object.Account, limit int) []suggestionEntity {

	result := make([]suggestionEntity, 0, min(len(candidates), limit))

	for _, candidate := range candidates {

		if len(result) >= limit {
			break
		}

		account, exists := accounts[candidate.ActorID]

		// RULE: Bots are never suggested, and some are only recognized once their actor is loaded
		if !exists || account.Bot {
			continue
		}

		sources := candidate.WireSources()

		entity := suggestionEntity{
			Source:  model.SuggestionLegacySource(sources),
			Sources: sources,
			Account: account,
		}

		if extension := withLanguages(withSignals(suggestionExtensionFor(candidate, publications), candidate), candidate); extension != nil {
			entity.Emissary = extension
		}

		result = append(result, entity)
	}

	return result
}

// suggestionsForClient returns the candidates a client may receive: every one when it asked for interests, and
// otherwise every one but those suggested only for the User's interests, each without its interests
func suggestionsForClient(candidates []model.SuggestionCandidate, includeInterests bool) []model.SuggestionCandidate {

	if includeInterests {
		return candidates
	}

	result := make([]model.SuggestionCandidate, 0, len(candidates))

	for _, candidate := range candidates {

		if candidate.IsInterestOnly() {
			continue
		}

		candidate.Interests = nil
		candidate.RelatedInterests = nil
		candidate.FeaturedInCount, candidate.PinnedCount, candidate.DirectoryCount, candidate.OptedIn = 0, 0, 0, false
		result = append(result, candidate)
	}

	return result
}

// suggestionsWithoutLanguages returns the candidates without their languages, so none reaches the wire
func suggestionsWithoutLanguages(candidates []model.SuggestionCandidate) []model.SuggestionCandidate {

	for index := range candidates {
		candidates[index].Languages = nil
		candidates[index].LanguageMatch = model.LanguageMatchUnknown
	}

	return candidates
}

// withLanguages adds a candidate's known languages, and how they compare with the reader's, to an extension
// (creating one when there is none): nothing when its languages are not known
func withLanguages(extension *suggestionExtension, candidate model.SuggestionCandidate) *suggestionExtension {

	if len(candidate.Languages) == 0 {
		return extension
	}

	if extension == nil {
		extension = &suggestionExtension{}
	}

	extension.Languages = slices.Clone(candidate.Languages)

	if candidate.LanguageMatch != model.LanguageMatchUnknown {
		extension.LanguageMatch = model.LanguageMatchName(candidate.LanguageMatch)
	}

	return extension
}

// suggestionExtensionFor returns the `emissary` extension for a candidate that publications recommend, or that
// features hashtags the User follows, or nil.  A publication's pick names the reason when there is one, since a
// person chose it; otherwise the interests do.
func suggestionExtensionFor(candidate model.SuggestionCandidate, publications map[primitive.ObjectID]object.Account) *suggestionExtension {

	recommendedBy := make([]object.Account, 0, model.SuggestionRecommendedByMax)
	names := make([]string, 0, model.SuggestionRecommendedByMax)

	for _, publicationID := range candidate.RecommendedBy {

		if len(recommendedBy) >= model.SuggestionRecommendedByMax {
			break
		}

		if account, exists := publications[publicationID]; exists {
			recommendedBy = append(recommendedBy, account)
			names = append(names, suggestionAccountName(account))
		}
	}

	if len(recommendedBy) > 0 {
		return &suggestionExtension{
			RecommendedBy:    recommendedBy,
			Interests:        slices.Clone(candidate.Interests),
			RelatedInterests: slices.Clone(candidate.RelatedInterests),
			Topics:           interestTopics(candidate.Interests),
			Reason:           model.SuggestionReason(names, len(candidate.RecommendedBy)),
		}
	}

	if len(candidate.Interests) > 0 {
		return &suggestionExtension{
			Interests:        slices.Clone(candidate.Interests),
			RelatedInterests: slices.Clone(candidate.RelatedInterests),
			Topics:           interestTopics(candidate.Interests),
			Reason:           model.SuggestionInterestReason(candidate.Interests),
		}
	}

	if len(candidate.RelatedInterests) > 0 {
		return &suggestionExtension{
			RelatedInterests: slices.Clone(candidate.RelatedInterests),
			Reason:           model.SuggestionRelatedInterestReason(candidate.RelatedInterests),
		}
	}

	return nil
}

// withSignals adds the facts that rank a candidate (collections, pinned posts, directory listings, an opt-in) to
// an extension, creating one when there is none, and names them in the reason when nothing else already does.
// It adds nothing for a candidate without signals, so a client that did not ask for them sees none.
func withSignals(extension *suggestionExtension, candidate model.SuggestionCandidate) *suggestionExtension {

	if !candidate.HasSignals() {
		return extension
	}

	if extension == nil {
		extension = &suggestionExtension{}
	}

	extension.FeaturedIn = candidate.FeaturedInCount
	extension.PinnedPosts = candidate.PinnedCount
	extension.ListedIn = candidate.DirectoryCount
	extension.OptedIn = candidate.OptedIn

	if extension.Reason == "" {
		extension.Reason = model.SuggestionSignalReason(candidate.FeaturedInCount, candidate.DirectoryCount)
	}

	return extension
}

// interestTopics returns the topic (model.CanonicalTopic) of each matched hashtag, each once, in order
func interestTopics(names []string) []string {

	result := make([]string, 0, len(names))

	for _, name := range names {
		if topic := model.CanonicalTopic(name); (topic != "") && !slices.Contains(result, topic) {
			result = append(result, topic)
		}
	}

	return result
}

// suggestionAccountName returns the name an account is shown by
func suggestionAccountName(account object.Account) string {

	if name := strings.TrimSpace(account.DisplayName); name != "" {
		return name
	}

	return account.Username
}
