package mastodon

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
)

// Starter pack list sizes
const (
	starterPacksDefault = 10
	starterPacksMax     = service.StarterPacksMax
)

// starterPackEntity is Emissary's starter pack: a publication's Recommends list offered to the User because its
// topics match hashtags they follow.  Mastodon defines no way to list Collections by topic, so this is Emissary's
// own entity at Emissary's own path, and nothing in it pretends to be a Mastodon value.  The list itself, as
// Mastodon describes it, is at GET /api/v1/collections/{collection_id}.
type starterPackEntity struct {
	ID             string             `json:"id"`                        // The pack's ID: a local list's Collection ID, or a remote pack's own ID
	URI            string             `json:"uri"`                       // A local list's FEP-7aa9 FeaturedCollection id, or a remote pack's page
	URL            string             `json:"url"`                       // Where the pack is shown: the owner's profile, or the remote pack's page
	Name           string             `json:"name"`                      // The pack's name
	Description    string             `json:"description"`               // The pack's description (plain text), or ""
	Account        *object.Account    `json:"account,omitempty"`         // The publication that keeps a local list; absent for a remote pack, whose curator is not known here
	Source         string             `json:"source"`                    // "local" for a Recommends list on this server, or the website a remote pack comes from
	Attribution    *starterPackCredit `json:"attribution,omitempty"`     // Whom a client must credit when it shows a remote pack
	Topics         []string           `json:"topics"`                    // The pack's topics, without "#"
	TopicsDerived  bool               `json:"topics_derived,omitempty"`  // TRUE when the topics were derived from a remote pack's name and description, because its source sets none
	TopicsInferred bool               `json:"topics_inferred,omitempty"` // TRUE when the topics were inferred from the members' featured hashtags, because nothing else names any
	MatchedTags    []string           `json:"matched_tags"`              // The hashtags the User follows whose topic is one of the pack's (the same tag or a synonym), in the User's spelling, without "#"
	MatchedTopics  []string           `json:"matched_topics,omitempty"`  // The topics through which matched_tags matched, such as "ai" for a followed #MachineLearning
	RelatedTags    []string           `json:"related_tags,omitempty"`    // The hashtags the User follows whose topic is only related to one of the pack's
	Reason         string             `json:"reason"`                    // A plain-text sentence, such as "Based on your interest in #Writing"
	Language       *string            `json:"language"`                  // The pack's language as its curator set it (as Mastodon's Collection `language`: ISO 639-1, or null)
	Languages      []string           `json:"languages,omitempty"`       // The languages the pack is in, when known: the curator's language, the curator's own languages, the remote page's, or most of its members'
	LanguagesFrom  string             `json:"languages_from,omitempty"`  // Where `languages` came from: "list", "owner", "source", or "members"
	LanguageMatch  string             `json:"language_match,omitempty"`  // "match" or "other": whether the pack is in one of the reader's languages, when both are known
	MemberCount    int                `json:"members_count"`             // How many accounts follow (the length of `accounts`)
	Accounts       []object.Account   `json:"accounts"`                  // The accounts on the pack that may be suggested to the User, in the pack's order
}

// starterPackSourceLocal names a pack kept on this server
const starterPackSourceLocal = "local"

// starterPackCredit names the website a remote pack comes from, and its page, which a client must link
type starterPackCredit struct {
	Name string `json:"name"` // The website, such as "fedidevs.com"
	URL  string `json:"url"`  // The pack's page there
}

// GetStarterPacks serves GET /api/v1/emissary/starter_packs: the Recommends lists whose topics match hashtags
// the User follows, best first (most matched hashtags, then most members), each with the accounts on it that
// may be suggested to this User.  `include_untopiced=true` (`1`, `on`) adds remote packs that name no topic at
// all, after every match.  It authorizes exactly as follow suggestions do (a Bearer token through the
// same Authorizer, a User, and `read`, `read:accounts`, or `read:collections`).  `limit` defaults to 10 and caps
// at 20.  There is no "follow all": a client follows each account through POST /api/v1/accounts/:id/follow,
// as Mastodon offers no bulk follow.
func GetStarterPacks(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetStarterPacks"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasStarterPacksScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		if hasInvalidLanguages(ctx.QueryParams()) {
			return answerInvalidLanguages(ctx)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			return derp.Wrap(err, location, "Loading User", auth.UserID)
		}

		includeUntopiced := suggestionsIncludeInterests(ctx.QueryParam("include_untopiced"))
		languages, _ := languageFilterFor(factory, session, &user, ctx.Request())
		list, err := factory.Suggestion().StarterPacks(session, &user, starterPacksLimit(ctx.QueryParam("limit")), time.Now(), includeUntopiced, languages)

		if err != nil {
			return derp.Wrap(err, location, "Computing starter packs", auth.UserID)
		}

		return ctx.JSON(http.StatusOK, buildStarterPacks(factory.Host(), list))
	}
}

// buildStarterPacks describes every pack, reading nothing: local accounts come from the Users the service
// loaded, and remote accounts from what this server stores about them (their name and avatar), so a page of
// packs never makes a request to another server.  A member with no account to show is left out, and a pack
// left with no member is not sent.
func buildStarterPacks(host string, list service.StarterPackList) []starterPackEntity {

	result := make([]starterPackEntity, 0, len(list.Packs))

	for _, pack := range list.Packs {

		accounts := make([]object.Account, 0, len(pack.Members))

		for _, member := range pack.Members {

			if account, ok := starterPackAccount(host, list, member); ok {
				accounts = append(accounts, account)
			}
		}

		if len(accounts) == 0 {
			continue
		}

		entity := starterPackEntity{
			ID:             pack.ID(),
			Name:           pack.Name(),
			Source:         starterPackSourceLocal,
			Topics:         slices.Clone(pack.Topics),
			TopicsDerived:  pack.TopicsDerived,
			TopicsInferred: pack.TopicsInferred,
			MatchedTags:    slices.Clone(pack.MatchedTags),
			MatchedTopics:  pack.MatchedTopics(),
			RelatedTags:    slices.Clone(pack.RelatedTags),
			Reason:         starterPackReason(pack),
			MemberCount:    len(accounts),
			Language:       starterPackLanguage(pack),
			Languages:      slices.Clone(pack.Languages),
			LanguagesFrom:  pack.LanguagesFrom,
			Accounts:       accounts,
		}

		if (len(pack.Languages) > 0) && (pack.LanguageMatch != model.LanguageMatchUnknown) {
			entity.LanguageMatch = model.LanguageMatchName(pack.LanguageMatch)
		}

		if pack.IsRemote() {
			credit := model.RemotePackCredit(pack.Remote.Source)
			entity.URI = pack.Remote.SourceURL
			entity.URL = pack.Remote.SourceURL
			entity.Description = pack.Remote.Description
			entity.Source = credit
			entity.Attribution = &starterPackCredit{Name: credit, URL: pack.Remote.SourceURL}

			// A pack with no topic is sent only on request, and says where it is from instead of why
			if entity.Reason == "" {
				entity.Reason = "A starter pack from " + credit
			}
		} else {
			owner := pack.Owner
			account := owner.Toot(host)
			entity.URI = owner.ActivityPubRecommendsCollectionURL()
			entity.URL = owner.ProfileURL
			entity.Description = strings.TrimSpace(owner.RecommendsSummary)
			entity.Account = &account
		}

		result = append(result, entity)
	}

	return result
}

// starterPackLanguage returns a pack's language as Mastodon's Collection writes it: the language its curator set
// (a local list's RecommendsLanguage, or the one language a remote pack's page names), as an ISO 639-1 code, or
// nil.  A language inferred from members or from the owner is never written here, because no one declared it.
func starterPackLanguage(pack model.StarterPack) *string {

	switch pack.LanguagesFrom {

	case model.StarterPackLanguagesFromList:
		return mastodonLanguage(pack.Owner.RecommendsLanguageCode())

	case model.StarterPackLanguagesFromSource:
		if len(pack.Languages) == 1 {
			return mastodonLanguage(pack.Languages[0])
		}
	}

	return nil
}

// mastodonLanguage returns a language as Mastodon writes one (model.MastodonLanguage), or nil when it has no
// ISO 639-1 code
func mastodonLanguage(value string) *string {

	if language := model.MastodonLanguage(value); language != "" {
		return &language
	}

	return nil
}

// starterPackReason names why a pack is offered: the hashtags it matches in full, or else those it matches
// through a related topic
func starterPackReason(pack model.StarterPack) string {

	if len(pack.MatchedTags) > 0 {
		return model.StarterPackReason(pack.MatchedTags)
	}

	return model.StarterPackRelatedReason(pack.RelatedTags)
}

// starterPackAccount describes one member, or returns FALSE when there is nothing to describe it from, or it is
// known to be a bot
func starterPackAccount(host string, list service.StarterPackList, member model.SuggestionCandidate) (object.Account, bool) {

	if member.IsLocal() {

		user, exists := list.Users[member.LocalUserID]

		if !exists {
			return object.Account{}, false
		}

		return user.Toot(host), true
	}

	profile, known := list.Profiles[member.ActorID]

	if known && profile.IsBot {
		return object.Account{}, false
	}

	name, iconURL := profile.Name, profile.IconURL

	if item, exists := list.Items[member.ActorID]; exists {
		name, iconURL = item.ActorName, item.ActorIconURL
	}

	return model.RemoteActorAccount(member.ActorID, name, iconURL, time.Time{}, host), true
}

// starterPacksLimit reads the "limit" parameter: 10 when absent or invalid, at most 20
func starterPacksLimit(value string) int {

	limit, err := strconv.Atoi(value)

	if (err != nil) || (limit <= 0) {
		return starterPacksDefault
	}

	return min(limit, starterPacksMax)
}

// hasStarterPacksScope returns TRUE when the token carries `read`, `read:accounts` (the scope of follow
// suggestions, which a pack's members are), or `read:collections` (the scope of Mastodon's Collections, which a
// pack is)
func hasStarterPacksScope(scopes []string) bool {
	return hasSuggestionsScope(scopes) || hasCollectionsScope(scopes)
}
