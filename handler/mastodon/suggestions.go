package mastodon

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Suggestion list sizes, as Mastodon uses them
const (
	suggestionsDefault = 40
	suggestionsMax     = 80

	// suggestionsSlack is how many extra candidates are described, so that an account found to be a bot when its
	// actor is loaded can be dropped without leaving the list short
	suggestionsSlack = 10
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
// ignores it; a value in `sources` that a client does not know can fail the whole response.
type suggestionExtension struct {
	RecommendedBy []object.Account `json:"recommended_by"` // The publications the User follows or subscribes to that recommend this account, at most five
	Reason        string           `json:"reason"`         // A plain-text sentence, such as "Recommended by The Slow Hour"
}

// GetSuggestionsV2 serves Mastodon's follow suggestions, each with the reasons it is suggested.  It is not in
// toot, whose Suggestion has no `sources`, so it reads its own Bearer token through the same Authorizer and
// requires the same scope that Mastodon does (read, or read:accounts).
// https://docs.joinmastodon.org/methods/suggestions/#v2
func GetSuggestionsV2(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetSuggestionsV2"

	return func(ctx echo.Context) error {

		suggestions, err := loadSuggestions(serverFactory, ctx.Request(), suggestionsLimit(ctx.QueryParam("limit")))

		if err != nil {
			return derp.Wrap(err, location, "Loading suggestions")
		}

		return ctx.JSON(http.StatusOK, suggestions)
	}
}

// GetSuggestionsV1 serves Mastodon's deprecated v1 follow suggestions: the same accounts as v2, as a plain list.
// https://docs.joinmastodon.org/methods/suggestions/#v1
func GetSuggestionsV1(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetSuggestionsV1"

	return func(ctx echo.Context) error {

		suggestions, err := loadSuggestions(serverFactory, ctx.Request(), suggestionsLimit(ctx.QueryParam("limit")))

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

// DeleteSuggestion dismisses a suggested account, so it is never suggested to this User again.  It always
// succeeds, as Mastodon's does, even for an account ID nobody knows.
// https://docs.joinmastodon.org/methods/suggestions/#remove
func DeleteSuggestion(serverFactory *server.Factory) func(model.Authorization, txn.DeleteSuggestion) (struct{}, error) {

	const location = "handler.mastodon.DeleteSuggestion"

	return func(auth model.Authorization, t txn.DeleteSuggestion) (struct{}, error) {

		// RULE: Only a User can dismiss a suggestion, and only their own
		if auth.UserID.IsZero() {
			return struct{}{}, nil
		}

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return struct{}{}, err
		}

		defer cancel()

		// An ID that names no account dismisses nothing, and still succeeds
		actorURL, err := resolveAccountURL(factory, session, t.AccountID)

		if err != nil {
			return struct{}{}, nil
		}

		// RULE: A failed write is reported, and the client still gets Mastodon's answer
		if err := factory.Suggestion().Dismiss(session, auth.UserID, actorURL); err != nil {
			derp.Report(derp.Wrap(err, location, "Dismissing suggestion", auth.UserID))
		}

		return struct{}{}, nil
	}
}

/******************************************
 * Helpers
 ******************************************/

// authorizeSuggestions checks the request's Bearer token as toot-echo does for its own routes: through the
// same Authorizer (signature, expiry, and a live OAuth grant), then the scope.  A request with no Bearer token
// is refused before anything else is read.
func authorizeSuggestions(serverFactory *server.Factory, request *http.Request) (model.Authorization, error) {

	const location = "handler.mastodon.authorizeSuggestions"

	header := request.Header.Get("Authorization")

	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return model.Authorization{}, derp.Unauthorized(location, "The access token is invalid")
	}

	auth, err := Authorizer(serverFactory)(request)

	if err != nil {
		return model.Authorization{}, derp.Wrap(err, location, "Authorizing request")
	}

	if !hasSuggestionsScope(auth.Scopes()) {
		return model.Authorization{}, derp.Forbidden(location, "This action is outside the authorized scopes")
	}

	// RULE: Suggestions are for a User, never for an application token alone
	if auth.UserID.IsZero() {
		return model.Authorization{}, derp.Forbidden(location, "This method requires an authenticated user", derp.WithCode(http.StatusUnprocessableEntity))
	}

	return auth, nil
}

// hasSuggestionsScope returns TRUE when the token carries `read` or `read:accounts`, which are the scopes
// Mastodon's suggestions endpoints accept
func hasSuggestionsScope(scopes []string) bool {

	for _, scope := range scopes {
		if (scope == "read") || (scope == "read:accounts") {
			return true
		}
	}

	return false
}

// suggestionsLimit reads the "limit" parameter, keeping it within Mastodon's bounds (default 40, at most 80)
func suggestionsLimit(value string) int {

	limit, err := strconv.Atoi(value)

	if err != nil || limit <= 0 {
		return suggestionsDefault
	}

	return min(limit, suggestionsMax)
}

// loadSuggestions authorizes the request and returns the User's suggestions, at most `limit` of them
func loadSuggestions(serverFactory *server.Factory, request *http.Request, limit int) ([]suggestionEntity, error) {

	const location = "handler.mastodon.loadSuggestions"

	auth, err := authorizeSuggestions(serverFactory, request)

	if err != nil {
		return nil, derp.Wrap(err, location, "Authorizing request")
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

	list, err := factory.Suggestion().Query(session, &user, limit+suggestionsSlack, time.Now())

	if err != nil {
		return nil, derp.Wrap(err, location, "Computing suggestions", auth.UserID)
	}

	accounts := suggestionAccounts(factory, session, auth, list)
	publications := suggestionPublicationAccounts(factory, session, auth, list)

	return buildSuggestions(list.Candidates, accounts, publications, limit), nil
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
// values; a publication's recommendation travels only in the `emissary` extension, and a candidate with no
// standard reason is sent `sources: []` and `source: "global"`.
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

		sources := model.SuggestionSources(candidate.Sources)

		entity := suggestionEntity{
			Source:  model.SuggestionLegacySource(sources),
			Sources: sources,
			Account: account,
		}

		if extension := suggestionExtensionFor(candidate, publications); extension != nil {
			entity.Emissary = extension
		}

		result = append(result, entity)
	}

	return result
}

// suggestionExtensionFor returns the `emissary` extension for a candidate that publications recommend, or nil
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

	if len(recommendedBy) == 0 {
		return nil
	}

	return &suggestionExtension{
		RecommendedBy: recommendedBy,
		Reason:        model.SuggestionReason(names, len(candidate.RecommendedBy)),
	}
}

// suggestionAccountName returns the name an account is shown by
func suggestionAccountName(account object.Account) string {

	if name := strings.TrimSpace(account.DisplayName); name != "" {
		return name
	}

	return account.Username
}
