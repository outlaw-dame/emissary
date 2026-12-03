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
	ID          string           `json:"id"`            // The pack's ID, which is also its Collection ID
	URI         string           `json:"uri"`           // The FEP-7aa9 FeaturedCollection's id
	URL         string           `json:"url"`           // The owner's profile, where the list is shown
	Name        string           `json:"name"`          // The list's name
	Description string           `json:"description"`   // The list's description (plain text), or ""
	Account     object.Account   `json:"account"`       // The publication that keeps the list
	Topics      []string         `json:"topics"`        // The list's topics, without "#": its own topic, or else the publication's featured hashtags
	MatchedTags []string         `json:"matched_tags"`  // The hashtags the User follows that the topics match, in the User's spelling, without "#"
	Reason      string           `json:"reason"`        // A plain-text sentence, such as "Based on your interest in #Writing"
	MemberCount int              `json:"members_count"` // How many accounts follow (the length of `accounts`)
	Accounts    []object.Account `json:"accounts"`      // The accounts on the list that may be suggested to the User, in the owner's order
}

// GetStarterPacks serves GET /api/v1/emissary/starter_packs: the Recommends lists whose topics match hashtags
// the User follows, best first (most matched hashtags, then most members), each with the accounts on it that
// may be suggested to this User.  It authorizes exactly as follow suggestions do (a Bearer token through the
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

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			return derp.Wrap(err, location, "Loading User", auth.UserID)
		}

		list, err := factory.Suggestion().StarterPacks(session, &user, starterPacksLimit(ctx.QueryParam("limit")), time.Now())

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

		owner := pack.Owner

		result = append(result, starterPackEntity{
			ID:          owner.UserID.Hex(),
			URI:         owner.ActivityPubRecommendsCollectionURL(),
			URL:         owner.ProfileURL,
			Name:        pack.Name(),
			Description: strings.TrimSpace(owner.RecommendsSummary),
			Account:     owner.Toot(host),
			Topics:      slices.Clone(pack.Topics),
			MatchedTags: slices.Clone(pack.MatchedTags),
			Reason:      model.StarterPackReason(pack.MatchedTags),
			MemberCount: len(accounts),
			Accounts:    accounts,
		})
	}

	return result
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

	if profile, known := list.Profiles[member.ActorID]; known && profile.IsBot {
		return object.Account{}, false
	}

	item := list.Items[member.ActorID]
	return model.RemoteActorAccount(member.ActorID, item.ActorName, item.ActorIconURL, time.Time{}, host), true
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
