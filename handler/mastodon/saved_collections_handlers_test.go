package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/exp"
	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests call the three handlers with real signed tokens, against a real domain, so what they prove is
// what a client would get: the scope each route asks for, who a save belongs to, and what each refusal says.

// tokenFor stores an OAuth grant for the User and signs an access token for it with the given scopes
func (test followTestServer) tokenFor(t *testing.T, user model.Authorization, scope string) string {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	grant := model.NewOAuthUserToken()
	grant.UserID = user.UserID
	grant.ClientID = primitive.NewObjectID()
	grant.Scopes = model.ParseOAuthScopes(scope)
	require.NoError(t, test.domain.OAuthUserToken().Save(session, &grant, "test"))

	claims := model.NewAuthorization()
	claims.UserID = user.UserID
	claims.ClientID = grant.ClientID
	claims.Scope = scope
	claims.OAuthUserTokenID = grant.OAuthUserTokenID
	claims.ExpiresAt = jwt.NewNumericDate(time.Now().Add(time.Hour))

	token, err := test.domain.JWT().NewToken(&claims)
	require.NoError(t, err)

	return token
}

// revokeAll deletes every grant of the User, as disconnecting an app does
func (test followTestServer) revokeAll(t *testing.T, userID primitive.ObjectID) {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	require.NoError(t, session.Collection("OAuthUserToken").HardDelete(exp.Equal("userId", userID)))
}

// call runs a handler as a request to this domain.  The path parameter is the Collection id.
func (test followTestServer) call(handler echo.HandlerFunc, method string, target string, token string, id string) *httptest.ResponseRecorder {

	e := echo.New()
	e.JSONSerializer = JSONSerializer{} // as server.go installs it
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, target, nil)
	request.Host = test.hostname

	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}

	ctx := e.NewContext(request, recorder)
	ctx.SetParamNames("id")
	ctx.SetParamValues(id)

	if err := handler(ctx); err != nil {
		e.HTTPErrorHandler(err, ctx)
	}

	return recorder
}

func (test followTestServer) save(token string, id string) *httptest.ResponseRecorder {
	return test.call(PostSaveCollection(test.server), http.MethodPost, "/api/v1/emissary/collections/"+id+"/save", token, id)
}

func (test followTestServer) unsave(token string, id string) *httptest.ResponseRecorder {
	return test.call(PostUnsaveCollection(test.server), http.MethodPost, "/api/v1/emissary/collections/"+id+"/unsave", token, id)
}

func (test followTestServer) list(token string, query string) *httptest.ResponseRecorder {
	return test.call(GetSavedCollections(test.server), http.MethodGet, "/api/v1/emissary/saved_collections?"+query, token, "")
}

// savedIDs reads the ids a list answered with
func savedIDs(t *testing.T, recorder *httptest.ResponseRecorder) []string {

	t.Helper()
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var entries []struct {
		ID string `json:"id"`
	}

	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &entries))

	result := make([]string, 0, len(entries))

	for _, entry := range entries {
		result = append(result, entry.ID)
	}

	return result
}

// nextMaxID reads the max_id the Link header names, or "" when there is no next page
func nextMaxID(t *testing.T, recorder *httptest.ResponseRecorder) string {

	t.Helper()

	link := recorder.Header().Get("Link")

	if link == "" {
		return ""
	}

	require.True(t, strings.HasSuffix(link, `>; rel="next"`), link)
	parsed, err := url.Parse(strings.TrimSuffix(strings.TrimPrefix(link, "<"), `>; rel="next"`))
	require.NoError(t, err)

	return parsed.Query().Get("max_id")
}

// listedPublication saves a public publication whose Recommends list a viewer can see
func (test followTestServer) listedPublication(t *testing.T, name string) model.User {

	t.Helper()

	owner := test.newPublication(t, name, true)
	member := test.newPublication(t, name+"member", true)
	test.recommend(t, owner, member, true)

	return owner
}

// savedCollectionRows counts the saved rows of a User straight from the database
func (test followTestServer) savedCollectionRows(t *testing.T, userID primitive.ObjectID) int64 {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	count, err := session.Collection("SavedCollection").Count(exp.Equal("userId", userID))
	require.NoError(t, err)

	return count
}

// blockUser makes the owner block the viewer, as an ACTOR rule
func (test followTestServer) blockUser(t *testing.T, owner model.User, viewer model.Authorization) {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	viewerUser := model.NewUser()
	require.NoError(t, test.domain.User().LoadByID(session, viewer.UserID, &viewerUser))

	rule := model.NewRule()
	rule.UserID = owner.UserID
	rule.Action = model.RuleActionBlock
	rule.Type = model.RuleTypeActor
	rule.Trigger = viewerUser.ActivityPubURL()
	rule.MatchKey = model.ActorMatchKeys(rule.Trigger)[0]

	// Written directly: Rule.Save resolves the actor's address over the network
	require.NoError(t, session.Collection("Rule").Save(&rule, "test"))
}

// setDiscoverable changes whether the owner's publication can be found
func (test followTestServer) setDiscoverable(t *testing.T, owner model.User, discoverable bool) {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	user := model.NewUser()
	require.NoError(t, test.domain.User().LoadByID(session, owner.UserID, &user))
	user.IsDiscoverable = discoverable
	require.NoError(t, test.domain.User().Save(session, &user, "test"))
}

// TestSavedCollectionsHandlers_Scopes proves each route asks for its own scope and for a signed-in token
func TestSavedCollectionsHandlers_Scopes(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	owner := test.listedPublication(t, "curator")
	id := owner.UserID.Hex()

	readOnly := test.tokenFor(t, alice, "read read:collections")
	writeOnly := test.tokenFor(t, alice, "write:collections")
	unrelated := test.tokenFor(t, alice, "read:statuses write:statuses")

	// No token and a made-up token are both 401
	for _, token := range []string{"", "not-a-jwt"} {
		for name, recorder := range map[string]*httptest.ResponseRecorder{
			"save":   test.save(token, id),
			"unsave": test.unsave(token, id),
			"list":   test.list(token, ""),
		} {
			require.Equal(t, http.StatusUnauthorized, recorder.Code, "%s with token %q", name, token)
			require.Equal(t, "private, no-store", recorder.Header().Get("Cache-Control"))
		}
	}

	// A read-only token cannot save or unsave, and nothing is written
	require.Equal(t, http.StatusForbidden, test.save(readOnly, id).Code)
	require.Equal(t, http.StatusForbidden, test.unsave(readOnly, id).Code)
	require.Equal(t, int64(0), test.savedCollectionRows(t, alice.UserID))

	// A write token saves
	saved := test.save(writeOnly, id)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())
	require.Equal(t, int64(1), test.savedCollectionRows(t, alice.UserID))

	// A write-only token cannot read the list; a read token can
	require.Equal(t, http.StatusForbidden, test.list(writeOnly, "").Code)
	require.Equal(t, []string{id}, savedIDs(t, test.list(readOnly, "")))

	// A token for other scopes can do none of the three
	require.Equal(t, http.StatusForbidden, test.save(unrelated, id).Code)
	require.Equal(t, http.StatusForbidden, test.unsave(unrelated, id).Code)
	require.Equal(t, http.StatusForbidden, test.list(unrelated, "").Code)

	// A read-only token cannot unsave what a write token saved
	require.Equal(t, http.StatusForbidden, test.unsave(readOnly, id).Code)
	require.Equal(t, int64(1), test.savedCollectionRows(t, alice.UserID))

	// A write token unsaves
	require.Equal(t, http.StatusOK, test.unsave(writeOnly, id).Code)
	require.Equal(t, int64(0), test.savedCollectionRows(t, alice.UserID))

	// A revoked grant is a 401 at once, whatever its scopes were
	test.revokeAll(t, alice.UserID)
	require.Equal(t, http.StatusUnauthorized, test.list(readOnly, "").Code)
	require.Equal(t, http.StatusUnauthorized, test.save(writeOnly, id).Code)
}

// TestSavedCollectionsHandlers_PerUser proves the token's User, never the path, owns a save
func TestSavedCollectionsHandlers_PerUser(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")
	owner := test.listedPublication(t, "curator")
	id := owner.UserID.Hex()

	aliceToken := test.tokenFor(t, alice, "read write")
	bobToken := test.tokenFor(t, bob, "read write")

	saved := test.save(aliceToken, id)
	require.Equal(t, http.StatusOK, saved.Code, saved.Body.String())

	var entity struct {
		ID         string `json:"id"`
		Saved      bool   `json:"saved"`
		SavesCount int    `json:"saves_count"`
	}

	require.NoError(t, json.Unmarshal(saved.Body.Bytes(), &entity))
	require.Equal(t, id, entity.ID)
	require.True(t, entity.Saved)
	require.Equal(t, 1, entity.SavesCount)

	// Saving again changes nothing
	require.Equal(t, http.StatusOK, test.save(aliceToken, id).Code)
	require.Equal(t, int64(1), test.savedCollectionRows(t, alice.UserID))

	// Bob sees none of Alice's saves, and his unsave leaves hers alone
	require.Empty(t, savedIDs(t, test.list(bobToken, "")))
	require.Equal(t, http.StatusOK, test.unsave(bobToken, id).Code)
	require.Equal(t, []string{id}, savedIDs(t, test.list(aliceToken, "")))

	// Bob's own save is a second row, and both see the count
	require.Equal(t, http.StatusOK, test.save(bobToken, id).Code)
	require.Equal(t, int64(1), test.savedCollectionRows(t, bob.UserID))

	list := test.list(aliceToken, "")
	require.Equal(t, http.StatusOK, list.Code)
	require.Contains(t, list.Body.String(), `"saves_count":2`)

	// An id in the path is only ever a Collection: nothing names another User's row
	require.Equal(t, http.StatusNotFound, test.save(aliceToken, alice.UserID.Hex()).Code)
	require.Equal(t, http.StatusNotFound, test.save(aliceToken, "x"+id[1:]).Code)
}

// TestSavedCollectionsHandlers_Refusals proves a save is refused with 404 for every list the viewer may not
// know, with the same body, and with 403 only when the owner blocks the viewer
func TestSavedCollectionsHandlers_Refusals(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	token := test.tokenFor(t, alice, "read write")

	// A publication with a list but nobody consented to be featured
	unconsented := test.newPublication(t, "unconsented", true)
	test.recommend(t, unconsented, test.newPublication(t, "quiet", true), false)

	// A publication whose owner is not discoverable
	undiscoverable := test.newPublication(t, "undiscoverable", false)
	test.recommend(t, undiscoverable, test.newPublication(t, "featured", true), true)

	// A viewable list whose owner blocks Alice
	blocking := test.listedPublication(t, "blocking")
	test.blockUser(t, blocking, alice)

	var bodies []string

	for _, id := range []string{
		primitive.NewObjectID().Hex(),
		unconsented.UserID.Hex(),
		undiscoverable.UserID.Hex(),
		"not-an-id",
		strings.ToUpper("zzzzzzzzzzzzzzzzzzzzzzzz"),
	} {
		recorder := test.save(token, id)
		require.Equal(t, http.StatusNotFound, recorder.Code, id)
		bodies = append(bodies, recorder.Body.String())
	}

	for _, body := range bodies {
		require.Equal(t, bodies[0], body, "every missing list answers the same")
	}

	// The block is a 403, and saves nothing
	require.Equal(t, http.StatusForbidden, test.save(token, blocking.UserID.Hex()).Code)
	require.Equal(t, int64(0), test.savedCollectionRows(t, alice.UserID))

	// Unsave never looks at the list: it answers 200 for a list that does not exist or that blocks
	require.Equal(t, http.StatusOK, test.unsave(token, primitive.NewObjectID().Hex()).Code)
	require.Equal(t, http.StatusOK, test.unsave(token, blocking.UserID.Hex()).Code)
	require.Equal(t, http.StatusNotFound, test.unsave(token, "not-an-id").Code)

	// The owner of an undiscoverable list can still save their own
	ownerToken := test.tokenFor(t, model.Authorization{UserID: undiscoverable.UserID}, "write")
	require.Equal(t, http.StatusOK, test.save(ownerToken, undiscoverable.UserID.Hex()).Code)
}

// TestSavedCollectionsHandlers_Paging proves a page never ends early on hidden saves, and that max_id is
// the id of the last item, the same as the Link header names
func TestSavedCollectionsHandlers_Paging(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	token := test.tokenFor(t, alice, "read write")

	// Oldest first: three lists that stay visible, then lists that are gone
	visible := make([]string, 0, 3)

	for _, name := range []string{"one", "two", "three"} {
		id := test.listedPublication(t, name).UserID.Hex()
		require.Equal(t, http.StatusOK, test.save(token, id).Code)
		visible = append(visible, id)
	}

	session, cancel, err := test.domain.Session(60 * time.Second)
	require.NoError(t, err)
	defer cancel()

	for range 3 * 40 {
		_, _, err := test.domain.SavedCollection().Save(session, alice.UserID, primitive.NewObjectID().Hex())
		require.NoError(t, err)
	}

	// Newest saves are the hidden ones, so the first rows read are all hidden: the page must read past them
	page := test.list(token, "limit=2")
	require.Equal(t, []string{visible[2], visible[1]}, savedIDs(t, page))
	require.Equal(t, visible[1], nextMaxID(t, page), "the cursor is the id of the last item")

	// A client that pages by the last item's id gets the rest, and then no Link
	page = test.list(token, "limit=2&max_id="+visible[1])
	require.Equal(t, []string{visible[0]}, savedIDs(t, page))
	require.Empty(t, nextMaxID(t, page))

	// An empty page is the end: nothing after the oldest save
	page = test.list(token, "limit=2&max_id="+visible[0])
	require.Empty(t, savedIDs(t, page))
	require.Empty(t, nextMaxID(t, page))

	// An id that is not one of the User's saves has no place in the list, and an unusable one is ignored
	require.Empty(t, savedIDs(t, test.list(token, "max_id="+primitive.NewObjectID().Hex())))
	require.Equal(t, visible[2], savedIDs(t, test.list(token, "max_id=garbage"))[0])
	require.Equal(t, visible[2], savedIDs(t, test.list(token, "max_id=%24gt"))[0])

	// Another User cannot place a cursor in Alice's saves
	bob := test.newUser(t, "bob")
	require.Empty(t, savedIDs(t, test.list(test.tokenFor(t, bob, "read"), "max_id="+visible[1])))

	// A scan that reads past its bound still names where to go on
	for range savedCollectionsMaxScan + 1 {
		_, _, err := test.domain.SavedCollection().Save(session, bob.UserID, primitive.NewObjectID().Hex())
		require.NoError(t, err)
	}

	short := test.list(test.tokenFor(t, bob, "read"), "limit=2")
	require.Empty(t, savedIDs(t, short))
	require.NotEmpty(t, nextMaxID(t, short), "a short page still carries a Link")
}

// TestSavedCollectionsHandlers_HiddenSavesFreeTheLimit proves saves of lists that went away do not trap a
// User at the limit: the save that would pass it removes them first
func TestSavedCollectionsHandlers_HiddenSavesFreeTheLimit(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	token := test.tokenFor(t, alice, "read write")

	live := test.listedPublication(t, "live")
	require.Equal(t, http.StatusOK, test.save(token, live.UserID.Hex()).Code)

	// A list she saved, which then made itself private
	turned := test.listedPublication(t, "turned")
	require.Equal(t, http.StatusOK, test.save(token, turned.UserID.Hex()).Code)
	test.setDiscoverable(t, turned, false)

	session, cancel, err := test.domain.Session(2 * time.Minute)
	require.NoError(t, err)
	defer cancel()

	// Fill the rest of the limit with saves of lists that do not exist
	for test.savedCollectionRows(t, alice.UserID) < 1000 {
		_, _, err := test.domain.SavedCollection().Save(session, alice.UserID, primitive.NewObjectID().Hex())
		require.NoError(t, err)
	}

	fresh := test.listedPublication(t, "fresh")
	recorder := test.save(token, fresh.UserID.Hex())
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	// Only the live list and the new one are left
	require.Equal(t, int64(2), test.savedCollectionRows(t, alice.UserID))
	require.Equal(t, []string{fresh.UserID.Hex(), live.UserID.Hex()}, savedIDs(t, test.list(token, "")))
}

func TestPruneMemo(t *testing.T) {

	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	memo := newPruneMemo(time.Minute, 3)
	memo.now = func() time.Time { return now }

	first, second, third, fourth := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	require.False(t, memo.recent(first))

	memo.remember(first)
	require.True(t, memo.recent(first))
	require.False(t, memo.recent(second), "a note belongs to one User")

	now = now.Add(59 * time.Second)
	require.True(t, memo.recent(first))

	now = now.Add(time.Second)
	require.False(t, memo.recent(first), "a note ends at its ttl")
	require.Empty(t, memo.entries, "an expired note is dropped when it is read")

	memo.remember(first)
	memo.forget(first)
	require.False(t, memo.recent(first))

	// The memo never holds more than its size, and drops the expired first
	memo.remember(first)
	now = now.Add(2 * time.Minute)
	memo.remember(second)
	memo.remember(third)
	memo.remember(fourth)
	require.LessOrEqual(t, len(memo.entries), 3)
	require.True(t, memo.recent(fourth))
	require.True(t, memo.recent(third))
	require.True(t, memo.recent(second))

	memo.remember(first)
	require.LessOrEqual(t, len(memo.entries), 3)
	require.True(t, memo.recent(first), "the newest note is kept when the memo is full")
}

// TestSavedCollectionsHandlers_PruneIsBounded proves a User at the limit with nothing hidden is refused at
// once on repeat, that a prune which freed rows still lets the save through, and that the note expires
func TestSavedCollectionsHandlers_PruneIsBounded(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	token := test.tokenFor(t, alice, "read write")

	now := time.Now()
	memo := newPruneMemo(time.Minute, 100)
	memo.now = func() time.Time { return now }
	original := savedPrunes
	savedPrunes = memo
	defer func() { savedPrunes = original }()

	session, cancel, err := test.domain.Session(5 * time.Minute)
	require.NoError(t, err)
	defer cancel()

	// A small limit stands in for the real 1000, so the test does not create a thousand publications
	const limit = 12
	test.domain.SavedCollection().SetMaxPerUser(limit)
	defer test.domain.SavedCollection().SetMaxPerUser(0)

	// A full limit of lists that all still show
	for i := 0; i < limit; i++ {
		owner := test.listedPublication(t, "pub"+strconv.Itoa(i))
		_, _, err := test.domain.SavedCollection().Save(session, alice.UserID, owner.UserID.Hex())
		require.NoError(t, err)
	}

	fresh := test.listedPublication(t, "fresh")

	// The first refusal prunes and finds nothing, so it is remembered
	recorder := test.save(token, fresh.UserID.Hex())
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code, recorder.Body.String())
	require.True(t, memo.recent(alice.UserID))

	// Swap one saved list for one that then goes private.  Inside the window the scan is skipped, so the refusal stands and the row is still there.
	hidden := test.listedPublication(t, "hidden")
	require.NoError(t, test.domain.SavedCollection().Unsave(session, alice.UserID, savedIDs(t, test.list(token, "limit=1"))[0]))
	_, _, err = test.domain.SavedCollection().Save(session, alice.UserID, hidden.UserID.Hex())
	require.NoError(t, err)
	test.setDiscoverable(t, hidden, false)

	recorder = test.save(token, fresh.UserID.Hex())
	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code, "no scan inside the window")
	require.Equal(t, int64(limit), test.savedCollectionRows(t, alice.UserID))

	// After the window, the scan runs, frees the hidden row, and the save goes through
	now = now.Add(time.Minute)
	recorder = test.save(token, fresh.UserID.Hex())
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Equal(t, int64(limit), test.savedCollectionRows(t, alice.UserID))
	require.False(t, memo.recent(alice.UserID), "a prune that freed rows clears the note")
}

// TestSavedCollectionsHandlers_CursorIsPerUser proves a Collection id that only Alice saved is no cursor for
// Bob, who has older saves of his own that it would reveal if it resolved against Alice's rows
func TestSavedCollectionsHandlers_CursorIsPerUser(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")

	bobsList := test.listedPublication(t, "bobs")
	alicesList := test.listedPublication(t, "alices")

	bobToken := test.tokenFor(t, bob, "read write")
	aliceToken := test.tokenFor(t, alice, "read write")

	// Bob saves first, so his row is older than Alice's
	require.Equal(t, http.StatusOK, test.save(bobToken, bobsList.UserID.Hex()).Code)
	require.Equal(t, http.StatusOK, test.save(aliceToken, alicesList.UserID.Hex()).Code)

	require.Equal(t, []string{bobsList.UserID.Hex()}, savedIDs(t, test.list(bobToken, "")))

	page := test.list(bobToken, "max_id="+alicesList.UserID.Hex())
	require.Equal(t, http.StatusOK, page.Code)
	require.Empty(t, savedIDs(t, page), "Alice's id is no place in Bob's list")
	require.Empty(t, nextMaxID(t, page))
}
