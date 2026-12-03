package mastodon

import (
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
)

// collectionEntity is Mastodon 4.6's Collection entity, with only the values Mastodon defines.  toot's
// object.Collection cannot write `tag`, `url`, `description`, or `language` as null, which Mastodon does, so the
// Collections routes are served here rather than through toot.
// https://docs.joinmastodon.org/entities/Collection/
type collectionEntity struct {
	ID           string                  `json:"id"`           // The Collection's ID: the owner's UserID, since each publication keeps one Recommends list
	URI          string                  `json:"uri"`          // The FEP-7aa9 FeaturedCollection's id
	URL          *string                 `json:"url"`          // The owner's profile, where the list is shown
	Name         string                  `json:"name"`         // The list's name
	Description  *string                 `json:"description"`  // The list's description, or null (a local Collection's description is its plain text, as Mastodon serves it)
	Language     *string                 `json:"language"`     // Always null: a Recommends list records no language
	AccountID    string                  `json:"account_id"`   // The owner's account ID
	Local        bool                    `json:"local"`        // Always TRUE: only this server's lists are served
	Sensitive    bool                    `json:"sensitive"`    // Always FALSE: a Recommends list cannot be marked sensitive
	Discoverable bool                    `json:"discoverable"` // The owner's own consent to be featured and recommended (User.IsDiscoverable)
	Tag          *object.ShallowTag      `json:"tag"`          // The list's topic, or null when the owner chose none
	ItemCount    int                     `json:"item_count"`   // How many items follow
	Items        []object.CollectionItem `json:"items"`        // The accounts that consented, each "accepted"
	CreatedAt    string                  `json:"created_at"`   // When the oldest item was added (the list has no date of its own)
	UpdatedAt    string                  `json:"updated_at"`   // When an item last changed
}

// collectionWithAccountsEntity is Mastodon 4.6's CollectionWithAccounts
// https://docs.joinmastodon.org/entities/CollectionWithAccounts/
type collectionWithAccountsEntity struct {
	Collection collectionEntity `json:"collection"`
	Accounts   []object.Account `json:"accounts"`
}

// collectionsEntity is Mastodon 4.6's Collections wrapper, which GET /api/v1/accounts/:id/collections answers
type collectionsEntity struct {
	Collections []collectionEntity `json:"collections"`
}

// GetCollectionHandler serves GET /api/v1/collections/:id: a local publication's Recommends list as Mastodon's
// CollectionWithAccounts.  Only the items the Mastodon API and FEP-7aa9 may carry are listed: rows anyone may
// see whose account consented to being featured (Recommendation.IsFeatureAuthorized), exactly the items the
// FeaturedCollection federates.  Like Mastodon, it needs no token; one that is sent must be valid and carry
// `read` or `read:collections`.  Anything that is not a public publication's list is 404.
// https://docs.joinmastodon.org/methods/collections/#get_collection
func GetCollectionHandler(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetCollectionHandler"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeOptional(serverFactory, ctx.Request(), hasCollectionsScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		owner, items, found, err := loadRecommendsCollection(factory, session, ctx.Param("id"))

		if err != nil {
			return derp.Wrap(err, location, "Loading Collection")
		}

		if !found {
			return ctx.JSON(http.StatusNotFound, map[string]string{"error": "Record not found"})
		}

		accounts := recommendedAccounts(factory, session, auth, items, true)
		collection := buildCollectionEntity(factory.Host(), &owner, items, accounts)

		ordered := make([]object.Account, 0, len(items))

		for _, item := range items {
			if account, exists := accounts[item.ActorID]; exists {
				ordered = append(ordered, account)
			}
		}

		return ctx.JSON(http.StatusOK, collectionWithAccountsEntity{Collection: collection, Accounts: ordered})
	}
}

// GetAccountCollectionsHandler serves GET /api/v1/accounts/:account_id/collections: the Collections a local
// account keeps, which is its Recommends list while that list federates at least one item (as the actor's
// featuredCollections names it), and nothing for anyone else.  As on Mastodon, a list whose owner is not
// discoverable is listed only to the owner.  `limit` and `offset` are accepted and change nothing, because an
// account keeps at most one list.
// https://docs.joinmastodon.org/methods/collections/#get_collections
func GetAccountCollectionsHandler(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetAccountCollectionsHandler"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeOptional(serverFactory, ctx.Request(), hasCollectionsScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		result := collectionsEntity{Collections: []collectionEntity{}}

		owner, items, found, err := loadRecommendsCollection(factory, session, ctx.Param("id"))

		if err != nil {
			return derp.Wrap(err, location, "Loading Collection")
		}

		// RULE: Only a list that federates is listed, and an undiscoverable one only to its owner
		if !found || (len(items) == 0) || (!owner.IsDiscoverable && (auth.UserID != owner.UserID)) {
			return ctx.JSON(http.StatusOK, result)
		}

		accounts := recommendedAccounts(factory, session, auth, items, false)
		result.Collections = append(result.Collections, buildCollectionEntity(factory.Host(), &owner, items, accounts))

		return ctx.JSON(http.StatusOK, result)
	}
}

/******************************************
 * Helpers
 ******************************************/

// loadRecommendsCollection loads the Recommends list named by a Collection ID (the owner's UserID, or anything
// loadUserByAccountID accepts) and its federated items: the rows anyone may see whose account consented.  It
// is found only for a public publication, which is when its FeaturedCollection is served.
func loadRecommendsCollection(factory *service.Factory, session data.Session, id string) (model.User, []model.RecommendationItem, bool, error) {

	owner, err := loadUserByAccountID(factory, session, strings.TrimSpace(id))

	// RULE: An ID that names no local User names no Collection
	if err != nil {
		return owner, nil, false, nil
	}

	if !owner.IsPublic || !owner.IsPublication() || (owner.MovedTo != "") || owner.IsDeleted() {
		return owner, nil, false, nil
	}

	visible, err := factory.Recommendation().QueryVisible(session, owner.UserID, false)

	if err != nil {
		return owner, nil, false, derp.Wrap(err, "handler.mastodon.loadRecommendsCollection", "Querying Recommends list", owner.UserID)
	}

	return owner, federatedItems(visible), true, nil
}

// federatedItems keeps the rows that the Mastodon API and FEP-7aa9 may carry: those whose account consented
func federatedItems(items []model.RecommendationItem) []model.RecommendationItem {

	result := make([]model.RecommendationItem, 0, len(items))

	for _, item := range items {
		if item.IsVisibleToOthers() && item.IsFeatureAuthorized() {
			result = append(result, item)
		}
	}

	return result
}

// buildCollectionEntity describes a Recommends list as Mastodon's Collection, with one "accepted" item for each
// of the provided items that has an account.  It reads nothing.
func buildCollectionEntity(origin string, owner *model.User, items []model.RecommendationItem, accounts map[string]object.Account) collectionEntity {

	result := collectionEntity{
		ID:           owner.UserID.Hex(),
		URI:          owner.ActivityPubRecommendsCollectionURL(),
		Name:         model.StarterPack{Owner: *owner}.Name(),
		AccountID:    owner.UserID.Hex(),
		Local:        true,
		Discoverable: owner.IsDiscoverable,
		Items:        make([]object.CollectionItem, 0, len(items)),
	}

	if profileURL := owner.ProfileURL; profileURL != "" {
		result.URL = &profileURL
	}

	if summary := strings.TrimSpace(owner.RecommendsSummary); summary != "" {
		result.Description = &summary
	}

	if topic := owner.RecommendsTopicName(); topic != "" {
		result.Tag = collectionTag(origin, topic)
	}

	var created, updated int64

	for _, item := range items {

		account, exists := accounts[item.ActorID]

		if !exists {
			continue
		}

		result.Items = append(result.Items, object.CollectionItem{
			ID:        item.RecommendationID.Hex(),
			State:     "accepted",
			AccountID: account.ID,
			CreatedAt: model.MastodonDate(time.UnixMilli(item.CreateDate)),
		})

		if (created == 0) || (item.CreateDate < created) {
			created = item.CreateDate
		}

		updated = max(updated, item.UpdateDate, item.CreateDate)
	}

	result.ItemCount = len(result.Items)

	if created == 0 {
		created = owner.CreateDate
	}

	updated = max(updated, created)

	result.CreatedAt = model.MastodonDate(time.UnixMilli(created))
	result.UpdatedAt = model.MastodonDate(time.UnixMilli(updated))

	return result
}

// collectionTag returns a topic as Mastodon's ShallowTag: its name without "#", and its page on this server
// (origin is the server's own, as factory.Host() returns it: protocol and hostname)
func collectionTag(origin string, name string) *object.ShallowTag {
	return &object.ShallowTag{
		Name: name,
		URL:  strings.TrimSuffix(origin, "/") + "/tags/" + url.PathEscape(name),
	}
}

// recommendedAccounts describes the accounts on a Recommends list as Mastodon Accounts, keyed by actor id,
// without a single remote request: a local account comes from its User (only a public one, loaded in one
// query), and a remote one from what this server already stores about it (its name and avatar, kept only while
// it may be recommended).  With counts, each local account also carries its post count, which costs one query
// per account, so it is asked only for a list of at most RecommendationMaxPerOwner rows.
func recommendedAccounts(factory *service.Factory, session data.Session, auth model.Authorization, items []model.RecommendationItem, counts bool) map[string]object.Account {

	result := make(map[string]object.Account, len(items))
	localURLs := make([]string, 0, len(items))

	for _, item := range items {

		if sameHost(item.ActorID, factory.Host()) {
			localURLs = append(localURLs, item.ActorID)
			continue
		}

		result[item.ActorID] = model.RemoteActorAccount(item.ActorID, item.ActorName, item.ActorIconURL, time.Time{}, factory.Host())
	}

	if len(localURLs) == 0 {
		return result
	}

	users, err := factory.User().Query(session, exp.In("profileUrl", localURLs).AndEqual("isPublic", true))

	if err != nil {
		derp.Report(derp.Wrap(err, "handler.mastodon.recommendedAccounts", "Loading local accounts"))
		return result
	}

	for index := range users {

		if counts {
			result[users[index].ProfileURL] = tootUser(factory, session, auth, &users[index])
			continue
		}

		result[users[index].ProfileURL] = users[index].Toot(factory.Host())
	}

	return result
}

// authorizeOptional authorizes a request to a route Mastodon serves without a token: a request with no Bearer
// token is anonymous, and one with a token must pass the same Authorizer and carry one of the route's scopes
func authorizeOptional(serverFactory *server.Factory, request *http.Request, hasScope func([]string) bool) (model.Authorization, error) {

	const location = "handler.mastodon.authorizeOptional"

	header := request.Header.Get("Authorization")

	if strings.TrimSpace(header) == "" {
		return model.NewAuthorization(), nil
	}

	if !strings.HasPrefix(strings.ToLower(header), "bearer ") {
		return model.Authorization{}, derp.Unauthorized(location, "The access token is invalid")
	}

	auth, err := Authorizer(serverFactory)(request)

	if err != nil {
		return model.Authorization{}, derp.Wrap(err, location, "Authorizing request")
	}

	if !hasScope(auth.Scopes()) {
		return model.Authorization{}, derp.Forbidden(location, "This action is outside the authorized scopes")
	}

	return auth, nil
}

// hasCollectionsScope returns TRUE when the token carries `read` or `read:collections`, the scopes Mastodon's
// Collections reads accept
func hasCollectionsScope(scopes []string) bool {

	for _, scope := range scopes {
		if (scope == "read") || (scope == "read:collections") {
			return true
		}
	}

	return false
}
