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
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// forYouEntryView is the part of a For You entry these tests read
type forYouEntryView struct {
	ID         string          `json:"id"`
	Collection json.RawMessage `json:"collection"`
	Reason     *forYouReason   `json:"reason"`
}

// forYouSpec describes one NewsItem to put on a User's feed
type forYouSpec struct {
	originType string
	label      string
	tags       []string
	collection string
	state      string
	following  primitive.ObjectID
	primaryIDs []primitive.ObjectID
}

func (test followTestServer) forYouItem(t *testing.T, userID primitive.ObjectID, spec forYouSpec) model.NewsItem {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	newsItem := model.NewNewsItem()
	newsItem.UserID = userID
	newsItem.URL = "https://unreachable.invalid/posts/" + newsItem.NewsItemID.Hex()
	newsItem.Origin.URL = "https://unreachable.invalid/users/someone"
	newsItem.Origin.Type = spec.originType
	newsItem.Origin.Label = spec.label
	newsItem.Origin.FollowingID = spec.following
	newsItem.PrimaryFollowingIDs = spec.primaryIDs
	newsItem.MatchedTags = spec.tags
	newsItem.PublishDate = time.Now().Unix()

	if spec.state != "" {
		newsItem.StateID = spec.state
	}

	if spec.collection != "" {
		newsItem.AddCollectionIDs(spec.collection)
	}

	require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))

	return newsItem
}

// newPublicationFollowing gives the User a Following that counts as a publication
func (test followTestServer) newPublicationFollowing(t *testing.T, userID primitive.ObjectID) primitive.ObjectID {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	following := model.NewFollowing()
	following.UserID = userID
	following.ProfileURL = "https://unreachable.invalid/@writer-" + following.FollowingID.Hex()
	following.AccountType = model.AccountTypeWriter
	require.NoError(t, session.Collection("Following").Save(&following, "test"))

	return following.FollowingID
}

func (test followTestServer) forYou(method string, token string, query string) *httptest.ResponseRecorder {
	return test.call(GetEmissaryTimeline_ForYou(test.server), method, "/api/v1/emissary/timelines/for_you?"+query, token, "")
}

func forYouEntries(t *testing.T, recorder *httptest.ResponseRecorder) []forYouEntryView {

	t.Helper()
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var entries []forYouEntryView
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &entries))

	return entries
}

func forYouIDs(entries []forYouEntryView) []string {

	result := make([]string, 0, len(entries))

	for _, entry := range entries {
		result = append(result, entry.ID)
	}

	return result
}

func TestForYou_Refusals(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")

	require.Equal(t, http.StatusUnauthorized, test.forYou(http.MethodGet, "", "").Code)
	require.Equal(t, http.StatusUnauthorized, test.forYou(http.MethodHead, "", "").Code)

	// A token that belongs to no User
	require.Equal(t, http.StatusUnprocessableEntity, test.forYou(http.MethodGet, test.tokenFor(t, model.Authorization{}, "read"), "").Code)

	// Scopes that cannot read statuses, write-only among them
	for _, scope := range []string{"read:accounts", "write", "write:statuses", "follow"} {
		require.Equal(t, http.StatusForbidden, test.forYou(http.MethodGet, test.tokenFor(t, alice, scope), "").Code, scope)
	}

	// Either read scope is enough, and HEAD answers as GET does
	for _, scope := range []string{"read", "read:statuses"} {
		token := test.tokenFor(t, alice, scope)
		get := test.forYou(http.MethodGet, token, "")
		head := test.forYou(http.MethodHead, token, "")
		require.Equal(t, http.StatusOK, get.Code, scope)
		require.Equal(t, http.StatusOK, head.Code, scope)
		require.JSONEq(t, `[]`, get.Body.String())
		require.Equal(t, "private, no-store", get.Header().Get("Cache-Control"))
	}
}

func TestForYou_Content(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	owner := test.newPublication(t, "listowner", true)
	publication := test.newPublicationFollowing(t, alice.UserID)

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	_, _, err = test.domain.SavedCollection().Save(session, alice.UserID, owner.UserID.Hex())
	require.NoError(t, err)

	person := primitive.NewObjectID()

	following := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara Okafor", following: person})
	reply := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeReply, label: "Mara Okafor", following: person})
	boost := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeAnnounce, label: "Theo", following: person})
	reaction := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeLike, label: "Theo", following: person})
	tagged := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeTag, tags: []string{"writing"}})
	manyTags := test.forYouItem(t, alice.UserID, forYouSpec{tags: []string{"zine", "writing", "art"}})

	// None of these belong in For You
	absent := map[string]model.NewsItem{
		"publication post":   test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Writer", following: publication, primaryIDs: []primitive.ObjectID{publication}}),
		"collection post":    test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeCollection, collection: owner.UserID.Hex()}),
		"muted":              test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara", following: person, state: model.NewsItemStateMuted}),
		"disliked":           test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeDislike, label: "Mara", following: person}),
		"tag and collection": test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeTag, tags: []string{"writing"}, collection: owner.UserID.Hex()}),
	}

	entries := forYouEntries(t, test.forYou(http.MethodGet, test.tokenFor(t, alice, "read"), ""))

	// Newest first, and only the six
	require.Equal(t, []string{manyTags.NewsItemID.Hex(), tagged.NewsItemID.Hex(), reaction.NewsItemID.Hex(), boost.NewsItemID.Hex(), reply.NewsItemID.Hex(), following.NewsItemID.Hex()}, forYouIDs(entries))

	for name, item := range absent {
		require.NotContains(t, forYouIDs(entries), item.NewsItemID.Hex(), name)
	}

	byID := make(map[string]forYouEntryView)

	for _, entry := range entries {
		require.JSONEq(t, `null`, string(entry.Collection))
		require.NotNil(t, entry.Reason)
		byID[entry.ID] = entry
	}

	expect := func(item model.NewsItem, kind string, label string, source string) {
		t.Helper()
		reason := byID[item.NewsItemID.Hex()].Reason
		require.Equal(t, forYouReason{Kind: kind, Label: label, Source: source}, *reason)
	}

	expect(following, "following", "From Mara Okafor, who you follow", "Mara Okafor")
	expect(reply, "following", "From Mara Okafor, who you follow", "Mara Okafor")
	expect(boost, "boost", "Boosted by Theo", "Theo")
	expect(reaction, "reaction", "Liked by Theo", "Theo")
	expect(tagged, "tag", "From #writing, a hashtag you follow", "#writing")
	expect(manyTags, "tag", "From #art and 2 other hashtags you follow", "#art")

	// A publication's boost is somebody else's post, so it is For You
	boostedPublication := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeAnnounce, label: "Theo", following: publication})
	entries = forYouEntries(t, test.forYou(http.MethodGet, test.tokenFor(t, alice, "read"), ""))
	require.Contains(t, forYouIDs(entries), boostedPublication.NewsItemID.Hex())
}

func TestForYou_OnlyTheTokenUsersItems(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")

	var aliceIDs []string

	for index := 0; index < 3; index++ {
		mine := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara"})
		aliceIDs = append([]string{mine.NewsItemID.Hex()}, aliceIDs...)
		test.forYouItem(t, bob.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Bob's friend"})
	}

	bobsFirst := test.forYouItem(t, bob.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Bob's friend"})

	token := test.tokenFor(t, alice, "read")
	baseline := forYouIDs(forYouEntries(t, test.forYou(http.MethodGet, token, "")))
	require.Equal(t, aliceIDs, baseline)

	// Bob's id used as a cursor cannot move, shrink or widen Alice's page.  Cursors resolve only through her rows.
	for _, parameter := range []string{"max_id", "min_id", "since_id"} {
		recorder := test.forYou(http.MethodGet, token, parameter+"="+bobsFirst.NewsItemID.Hex())
		require.Equal(t, baseline, forYouIDs(forYouEntries(t, recorder)), parameter)
		require.NotContains(t, recorder.Body.String(), bobsFirst.NewsItemID.Hex())
	}

	// A user id in the query is not an input
	for _, query := range []string{"userId=" + bob.UserID.Hex(), "user_id=" + bob.UserID.Hex(), "account_id=" + bob.UserID.Hex()} {
		require.Equal(t, baseline, forYouIDs(forYouEntries(t, test.forYou(http.MethodGet, token, query))), query)
	}

	// And Bob sees only his own
	bobEntries := forYouEntries(t, test.forYou(http.MethodGet, test.tokenFor(t, bob, "read"), ""))
	require.Len(t, bobEntries, 4)
	require.NotContains(t, forYouIDs(bobEntries), baseline[0])
}

// nextLink returns the query string of the rel="next" URL in a Link header, or "" when there is none
func nextLink(t *testing.T, recorder *httptest.ResponseRecorder) string {

	t.Helper()

	for _, part := range strings.Split(recorder.Header().Get("Link"), ",") {
		if strings.Contains(part, `rel="next"`) {
			start, end := strings.Index(part, "<"), strings.Index(part, ">")
			parsed, err := url.Parse(part[start+1 : end])
			require.NoError(t, err)
			return parsed.RawQuery
		}
	}

	return ""
}

func TestForYou_Paging(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	token := test.tokenFor(t, alice, "read")

	// An empty feed sends no Link and an empty list
	recorder := test.forYou(http.MethodGet, token, "limit=2")
	require.JSONEq(t, `[]`, recorder.Body.String())
	require.Empty(t, recorder.Header().Get("Link"))

	var expected []string

	for index := 0; index < 5; index++ {
		item := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara"})
		expected = append([]string{item.NewsItemID.Hex()}, expected...)
	}

	// Five items, two at a time: 2, 2, 1.  The next link ends with the last page, however full the page before it.
	var seen []string
	query := "limit=2"
	pages := 0

	for query != "" && pages < 10 {
		recorder = test.forYou(http.MethodGet, token, query)
		entries := forYouEntries(t, recorder)
		require.NotEmpty(t, entries)
		seen = append(seen, forYouIDs(entries)...)
		pages++

		require.Contains(t, recorder.Header().Get("Link"), `rel="prev"`)

		query = nextLink(t, recorder)

		if pages < 3 {
			require.NotEmpty(t, query, "page %d has more behind it", pages)
			require.Len(t, entries, 2)
		} else {
			require.Empty(t, query, "the last page has no next link")
			require.Len(t, entries, 1)
		}
	}

	require.Equal(t, expected, seen)
	require.Equal(t, 3, pages)

	// Exactly full: four items at limit 2 end on a full page with nothing behind it
	carol := test.newUser(t, "carol")
	carolToken := test.tokenFor(t, carol, "read")

	for index := 0; index < 4; index++ {
		test.forYouItem(t, carol.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara"})
	}

	recorder = test.forYou(http.MethodGet, carolToken, "limit=2")
	query = nextLink(t, recorder)
	require.NotEmpty(t, query)
	recorder = test.forYou(http.MethodGet, carolToken, query)
	require.Len(t, forYouEntries(t, recorder), 2)
	require.Empty(t, nextLink(t, recorder), "a full last page has no next link")

	// Paging past the end gives an empty page and no Link at all
	recorder = test.forYou(http.MethodGet, token, "max_id="+strconv.FormatInt(1, 10))
	require.JSONEq(t, `[]`, recorder.Body.String())
	require.Empty(t, recorder.Header().Get("Link"))
}

func TestForYou_LimitIsClamped(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	token := test.tokenFor(t, alice, "read")

	for index := 0; index < 45; index++ {
		test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara"})
	}

	for limit, expected := range map[string]int{"0": 20, "-1": 20, "999999": 40, "abc": 20, "": 20, "5": 5} {
		recorder := test.forYou(http.MethodGet, token, "limit="+limit)
		require.Len(t, forYouEntries(t, recorder), expected, limit)
		require.NotEmpty(t, nextLink(t, recorder), limit)
	}
}

func TestReasonFor(t *testing.T) {

	long := strings.Repeat("x", 10000)

	tests := []struct {
		name     string
		item     model.NewsItem
		expected forYouReason
	}{
		{"html", item(model.OriginTypePrimary, `<img src=x onerror=alert(1)>Mara <b>O</b>`, nil), forYouReason{"following", "From Mara O, who you follow", "Mara O"}},
		{"script", item(model.OriginTypeAnnounce, `<script>alert(1)</script>Theo`, nil), forYouReason{"boost", "Boosted by Theo", "Theo"}},
		{"ampersand", item(model.OriginTypeLike, "Tom & Jerry", nil), forYouReason{"reaction", "Liked by Tom & Jerry", "Tom & Jerry"}},
		{"right to left override", item(model.OriginTypePrimary, "Mara\u202Eevil\u202C \u2066x\u2069", nil), forYouReason{"following", "From Maraevil x, who you follow", "Maraevil x"}},
		{"control characters", item(model.OriginTypePrimary, "Ma\x00ra\x07\u0085\u009f  \n\t Okafor", nil), forYouReason{"following", "From Mara Okafor, who you follow", "Mara Okafor"}},
		{"very long", item(model.OriginTypePrimary, long, nil), forYouReason{"following", "From " + long[:80] + ", who you follow", long[:80]}},
		{"long of wide runes", item(model.OriginTypeAnnounce, strings.Repeat("é", 500), nil), forYouReason{"boost", "Boosted by " + strings.Repeat("é", 80), strings.Repeat("é", 80)}},
		{"empty name", item(model.OriginTypePrimary, "", nil), forYouReason{"following", "From someone you follow", ""}},
		{"only markup", item(model.OriginTypeAnnounce, "<b></b>\u202E", nil), forYouReason{"boost", "Boosted by someone you follow", ""}},
		{"reply", item(model.OriginTypeReply, "Mara", nil), forYouReason{"following", "From Mara, who you follow", "Mara"}},
		{"one tag", item(model.OriginTypeTag, "", []string{"writing"}), forYouReason{"tag", "From #writing, a hashtag you follow", "#writing"}},
		{"two tags", item("", "", []string{"b", "a"}), forYouReason{"tag", "From #a and 1 other hashtag you follow", "#a"}},
		{"three tags", item(model.OriginTypeTag, "ignored name", []string{"c", "a", "b"}), forYouReason{"tag", "From #a and 2 other hashtags you follow", "#a"}},
		{"no tags stored", item(model.OriginTypeTag, "", nil), forYouReason{"tag", "From a hashtag you follow", ""}},
		{"hostile tag", item(model.OriginTypeTag, "", []string{"<b>x</b>\u202E"}), forYouReason{"tag", "From #x, a hashtag you follow", "#x"}},
	}

	for _, testCase := range tests {
		t.Run(testCase.name, func(t *testing.T) {
			require.Equal(t, testCase.expected, reasonFor(testCase.item))
		})
	}
}

func item(originType string, label string, tags []string) model.NewsItem {
	newsItem := model.NewNewsItem()
	newsItem.Origin.Type = originType
	newsItem.Origin.Label = label
	newsItem.MatchedTags = tags
	return newsItem
}

// Subscriptions and For You split the home timeline: together they are all of it, and no post is in both
func TestForYou_SplitsHomeWithSubscriptions(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	owner := test.newPublication(t, "listowner", true)
	publication := test.newPublicationFollowing(t, alice.UserID)
	person := primitive.NewObjectID()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	_, _, err = test.domain.SavedCollection().Save(session, alice.UserID, owner.UserID.Hex())
	require.NoError(t, err)

	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara", following: person})
	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Writer", following: publication, primaryIDs: []primitive.ObjectID{publication}})
	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeAnnounce, label: "Theo", following: publication})
	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeCollection, collection: owner.UserID.Hex()})
	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeTag, tags: []string{"writing"}})
	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeTag, tags: []string{"writing"}, collection: owner.UserID.Hex()})

	token := test.tokenFor(t, alice, "read")

	all := homeEntries(t, test.emissaryHome(token, ""))
	subscriptions := homeEntries(t, test.emissaryHome(token, "segment=subscriptions"))
	forYou := forYouEntries(t, test.forYou(http.MethodGet, token, ""))

	require.Len(t, all, 6)
	require.Len(t, subscriptions, 3)
	require.Len(t, forYou, 3)

	seen := make(map[string]int)

	for _, entry := range subscriptions {
		seen[entry.ID]++
	}

	for _, entry := range forYou {
		seen[entry.ID]++
	}

	for _, entry := range all {
		require.Equal(t, 1, seen[entry.ID], "every home post is in exactly one tab")
	}

	// Any other value is the whole home timeline, as before
	require.Len(t, homeEntries(t, test.emissaryHome(token, "segment=bogus")), 6)
	require.Len(t, homeEntries(t, test.emissaryHome(token, "segment=")), 6)

	// Subscriptions pages with the same cursors
	first := homeEntries(t, test.emissaryHome(token, "segment=subscriptions&limit=2"))
	require.Len(t, first, 2)
	rest := homeEntries(t, test.emissaryHome(token, "segment=subscriptions&limit=2&max_id="+rankOf(t, test, alice.UserID, first[1].ID)))
	require.Len(t, rest, 1)
}

func rankOf(t *testing.T, test followTestServer, userID primitive.ObjectID, newsItemID string) string {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	id, err := primitive.ObjectIDFromHex(newsItemID)
	require.NoError(t, err)

	var found model.NewsItem
	require.NoError(t, test.domain.NewsFeed().LoadByID(session, userID, id, &found))

	return strconv.FormatInt(found.Rank, 10)
}

// For You inherits the one serializer: its status fields are what the home route answers for the same post
func TestForYou_UsesTheSharedSerializer(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara"})

	token := test.tokenFor(t, alice, "read")

	decode := func(recorder *httptest.ResponseRecorder) map[string]any {
		var entries []map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &entries))
		require.Len(t, entries, 1)

		// The account's created_at is the time of the call for an account we have no record of
		if account, ok := entries[0]["account"].(map[string]any); ok {
			delete(account, "created_at")
		}

		return entries[0]
	}

	home := decode(test.emissaryHome(token, ""))
	forYou := decode(test.forYou(http.MethodGet, token, ""))

	require.Contains(t, forYou, "reason")
	delete(forYou, "reason")
	require.Equal(t, home, forYou)
}
