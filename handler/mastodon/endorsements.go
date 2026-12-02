package mastodon

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// An account's endorsements are its Recommends list, which holds at most service.RecommendationMaxPerOwner rows
const (
	endorsementsDefault = 40
	endorsementsMax     = 80
)

// GetEndorsements lists the accounts on the caller's own Recommends list, which is what Mastodon calls the
// accounts a profile features ("endorses").  Like everyone else, the owner sees only the rows that are
// shown publicly: none the recommended account removed itself from or refuses.
// https://docs.joinmastodon.org/methods/endorsements/#get
func GetEndorsements(serverFactory *server.Factory) func(model.Authorization, txn.GetEndorsements) ([]object.Account, toot.PageInfo, error) {

	const location = "handler.mastodon.GetEndorsements"

	return func(auth model.Authorization, t txn.GetEndorsements) ([]object.Account, toot.PageInfo, error) {

		// RULE: Caller-scoped: the list is always the token's own User's
		if auth.UserID.IsZero() {
			return []object.Account{}, toot.PageInfo{}, nil
		}

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return nil, toot.PageInfo{}, err
		}

		defer cancel()

		return endorsedAccounts(factory, session, auth, auth.UserID, t.MaxID, t.Limit)
	}
}

// GetAccount_Endorsements lists the accounts on a local publication's Recommends list (Mastodon 4.4's featured
// profiles), in the owner's order, and only the rows shown publicly.  A remote or private account endorses
// nobody here.
// https://docs.joinmastodon.org/methods/accounts/#endorsements
func GetAccount_Endorsements(serverFactory *server.Factory) func(model.Authorization, txn.GetAccount_Endorsements) ([]object.Account, toot.PageInfo, error) {

	const location = "handler.mastodon.GetAccount_Endorsements"

	return func(auth model.Authorization, t txn.GetAccount_Endorsements) ([]object.Account, toot.PageInfo, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return nil, toot.PageInfo{}, err
		}

		defer cancel()

		user, err := loadUserByAccountID(factory, session, t.ID)

		// RULE: Only a public local profile's list is shown, as on its page
		if (err != nil) || !user.IsPublic {
			return []object.Account{}, toot.PageInfo{}, nil
		}

		return endorsedAccounts(factory, session, auth, user.UserID, t.MaxID, t.Limit)
	}
}

// endorsedAccounts returns one page of an owner's visible Recommends rows as Mastodon Accounts.  The cursor
// (max_id) is the ID of the last row on the previous page, and a next page is offered while rows remain.
func endorsedAccounts(factory *service.Factory, session data.Session, auth model.Authorization, ownerID primitive.ObjectID, maxID string, limit int64) ([]object.Account, toot.PageInfo, error) {

	const location = "handler.mastodon.endorsedAccounts"

	// RULE: Everyone, the owner included, sees only the rows shown publicly
	items, err := factory.Recommendation().QueryVisible(session, ownerID, false)

	if err != nil {
		return nil, toot.PageInfo{}, derp.Wrap(err, location, "Querying Recommends list", ownerID)
	}

	page, next := endorsementPage(items, maxID, endorsementsLimit(limit))

	// Local accounts come from their Users, in one query
	localURLs := make([]string, 0, len(page))
	remoteURLs := make([]string, 0, len(page))

	for _, item := range page {
		if sameHost(item.ActorID, factory.Host()) {
			localURLs = append(localURLs, item.ActorID)
		} else {
			remoteURLs = append(remoteURLs, item.ActorID)
		}
	}

	accounts := make(map[string]object.Account, len(page))

	if len(localURLs) > 0 {

		users, err := factory.User().Query(session, exp.In("profileUrl", localURLs).AndEqual("isPublic", true))

		if err != nil {
			return nil, toot.PageInfo{}, derp.Wrap(err, location, "Loading local accounts", ownerID)
		}

		for _, user := range users {
			accounts[user.ProfileURL] = tootUser(factory, session, auth, &user)
		}
	}

	// Remote accounts are loaded through the caller's own client; one that cannot be loaded is shown from its URL
	client := factory.ActivityStream().UserClient(auth.UserID)

	for index, account := range loadRemoteAccounts(client, factory, session, remoteURLs) {
		accounts[remoteURLs[index]] = account
	}

	result := make([]object.Account, 0, len(page))

	for _, item := range page {
		if account, exists := accounts[item.ActorID]; exists {
			result = append(result, account)
		}
	}

	return result, toot.PageInfo{MaxID: next}, nil
}

// endorsementPage returns the rows after the one named by maxID (from the start when it is empty), at most
// `limit` of them, and the cursor of the next page, or "" when no rows remain.  A maxID that names no row (one
// removed since the previous page, or a crafted value) returns an empty page, never the first page again, so
// a client that pages until the list ends cannot loop.
func endorsementPage(items []model.RecommendationItem, maxID string, limit int) ([]model.RecommendationItem, string) {

	start := 0

	if maxID != "" {

		start = len(items)

		for index, item := range items {
			if item.RecommendationID.Hex() == maxID {
				start = index + 1
				break
			}
		}
	}

	if start >= len(items) {
		return []model.RecommendationItem{}, ""
	}

	end := min(start+limit, len(items))
	page := items[start:end]

	if end < len(items) {
		return page, page[len(page)-1].RecommendationID.Hex()
	}

	return page, ""
}

// endorsementsLimit keeps the "limit" parameter within Mastodon's bounds (default 40, at most 80)
func endorsementsLimit(limit int64) int {

	if limit <= 0 {
		return endorsementsDefault
	}

	return int(min(limit, endorsementsMax))
}
