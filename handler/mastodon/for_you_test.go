package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/exp"
	"github.com/benpate/toot/object"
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
		// A label is plain text, like a Mastodon display name: it is not parsed, escaped or unescaped, and the client shows it as text
		{"markup is text", item(model.OriginTypePrimary, `<img src=x onerror=alert(1)>Mara <b>O</b>`, nil), forYouReason{"following", "From <img src=x onerror=alert(1)>Mara <b>O</b>, who you follow", "<img src=x onerror=alert(1)>Mara <b>O</b>"}},
		{"ampersand", item(model.OriginTypeLike, "Tom & Jerry", nil), forYouReason{"reaction", "Liked by Tom & Jerry", "Tom & Jerry"}},
		{"entity is not decoded", item(model.OriginTypeLike, "Tom &amp; Jerry", nil), forYouReason{"reaction", "Liked by Tom &amp; Jerry", "Tom &amp; Jerry"}},
		{"quotes", item(model.OriginTypeAnnounce, `Dana "D" O'Neil`, nil), forYouReason{"boost", `Boosted by Dana "D" O'Neil`, `Dana "D" O'Neil`}},
		{"zero width space and byte order mark", item(model.OriginTypePrimary, "Ma\u200Bra\uFEFF Ok\u200Bafor", nil), forYouReason{"following", "From Mara Okafor, who you follow", "Mara Okafor"}},
		{"direction marks", item(model.OriginTypePrimary, "Ma\u200Era\u200F\u061C", nil), forYouReason{"following", "From Mara, who you follow", "Mara"}},
		{"emoji joined by zero width joiners", item(model.OriginTypeAnnounce, "Fam \U0001F468\u200D\U0001F469\u200D\U0001F467", nil), forYouReason{"boost", "Boosted by Fam \U0001F468\u200D\U0001F469\u200D\U0001F467", "Fam \U0001F468\u200D\U0001F469\u200D\U0001F467"}},
		{"variation selector", item(model.OriginTypeAnnounce, "Heart \u2764\uFE0F", nil), forYouReason{"boost", "Boosted by Heart \u2764\uFE0F", "Heart \u2764\uFE0F"}},
		{"persian name with a non-joiner", item(model.OriginTypePrimary, "\u0645\u06CC\u200C\u062E\u0648\u0627\u0647\u0645", nil), forYouReason{"following", "From \u0645\u06CC\u200C\u062E\u0648\u0627\u0647\u0645, who you follow", "\u0645\u06CC\u200C\u062E\u0648\u0627\u0647\u0645"}},
		{"devanagari with a joiner", item(model.OriginTypePrimary, "\u0915\u094D\u200D\u0937", nil), forYouReason{"following", "From \u0915\u094D\u200D\u0937, who you follow", "\u0915\u094D\u200D\u0937"}},
		{"right to left override", item(model.OriginTypePrimary, "Mara\u202Eevil\u202C \u2066x\u2069", nil), forYouReason{"following", "From Maraevil x, who you follow", "Maraevil x"}},
		{"control characters", item(model.OriginTypePrimary, "Ma\x00ra\x07\u0085\u009f  \n\t Okafor", nil), forYouReason{"following", "From Mara Okafor, who you follow", "Mara Okafor"}},
		{"very long", item(model.OriginTypePrimary, long, nil), forYouReason{"following", "From " + long[:80] + ", who you follow", long[:80]}},
		{"long of wide runes", item(model.OriginTypeAnnounce, strings.Repeat("é", 500), nil), forYouReason{"boost", "Boosted by " + strings.Repeat("é", 80), strings.Repeat("é", 80)}},
		{"empty name", item(model.OriginTypePrimary, "", nil), forYouReason{"following", "From someone you follow", ""}},
		{"only invisible characters", item(model.OriginTypeAnnounce, "\u200B\u202E\uFEFF \x00", nil), forYouReason{"boost", "Boosted by someone you follow", ""}},
		{"reply", item(model.OriginTypeReply, "Mara", nil), forYouReason{"following", "From Mara, who you follow", "Mara"}},
		{"one tag", item(model.OriginTypeTag, "", []string{"writing"}), forYouReason{"tag", "From #writing, a hashtag you follow", "#writing"}},
		{"two tags", item("", "", []string{"b", "a"}), forYouReason{"tag", "From #a and 1 other hashtag you follow", "#a"}},
		{"three tags", item(model.OriginTypeTag, "ignored name", []string{"c", "a", "b"}), forYouReason{"tag", "From #a and 2 other hashtags you follow", "#a"}},
		{"no tags stored", item(model.OriginTypeTag, "", nil), forYouReason{"tag", "From a hashtag you follow", ""}},
		{"hostile tag", item(model.OriginTypeTag, "", []string{"x\u202E\u200B"}), forYouReason{"tag", "From #x, a hashtag you follow", "#x"}},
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

// For You writes through the real serializer, so remote text is cleaned in it as it is on the home route: the
// status (content, spoiler, links, media, author) and the reason both.  The post is a hostile one (script, an
// onerror image, javascript: links, an author name with a direction override).
func TestForYou_CleansRemoteContent(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	actorURL, postURL := hostileRemote(t)

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	newsItem := model.NewNewsItem()
	newsItem.UserID = alice.UserID
	newsItem.URL = postURL
	newsItem.Origin.URL = actorURL
	newsItem.Origin.Type = model.OriginTypePrimary
	newsItem.Origin.Label = "Mallory\u202E\x00"
	newsItem.PublishDate = time.Now().Unix()
	require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))

	token := test.tokenFor(t, alice, "read")
	recorder := test.forYou(http.MethodGet, token, "")
	body := recorder.Body.String()

	requireClean(t, body)
	require.NotContains(t, body, "<svg")
	require.NotContains(t, body, "<style")

	var entries []struct {
		object.Status
		Reason forYouReason `json:"reason"`
	}
	require.NoError(t, json.Unmarshal([]byte(body), &entries))
	require.Len(t, entries, 1)

	status := entries[0].Status
	require.Regexp(t, `^<p>hello<br/?>world `, status.Content, "the post is there, cleaned, not dropped")
	require.Equal(t, "cw", status.SpoilerText)
	require.Equal(t, "Mallory", status.Account.DisplayName)
	require.Len(t, status.MediaAttachments, 1)
	require.Equal(t, "alt", status.MediaAttachments[0].Description)
	require.Equal(t, forYouReason{Kind: "following", Label: "From Mallory, who you follow", Source: "Mallory"}, entries[0].Reason)

	// And it is the same post, field for field, that the home route sends
	decode := func(recorder *httptest.ResponseRecorder) map[string]any {
		var list []map[string]any
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &list))
		require.Len(t, list, 1)

		if account, ok := list[0]["account"].(map[string]any); ok {
			delete(account, "created_at")
		}

		return list[0]
	}

	home := decode(test.emissaryHome(token, ""))
	forYou := decode(recorder)
	delete(forYou, "reason")
	require.Equal(t, home, forYou)
}

// What the user's own feed holds for private and direct posts is what For You and home both send.  A row only
// exists for a post that was delivered to this user (a followers-only post of someone they follow, a message
// addressed to them), and a row is read only by its owner's token.  NewsItem has no visibility of its own: the
// post's audience comes from the post, and For You marks it the same way home does, so a client can keep it
// out of anything it shares.
func TestForYou_PrivatePostsAreTheOwnersAlone(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")

	var base string

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {

		writer.Header().Set("Content-Type", "application/activity+json")

		document := map[string]any{
			"@context":     "https://www.w3.org/ns/activitystreams",
			"id":           base + request.URL.Path,
			"type":         "Note",
			"attributedTo": base + "/users/mara",
			"published":    "2026-09-18T09:00:00Z",
			"content":      "<p>post</p>",
		}

		switch request.URL.Path {
		case "/users/mara":
			document["type"] = "Person"
			document["preferredUsername"] = "mara"
			document["inbox"] = base + "/users/mara/inbox"
			document["outbox"] = base + "/users/mara/outbox"
			delete(document, "attributedTo")
			delete(document, "content")
		case "/posts/public":
			document["to"] = []string{"https://www.w3.org/ns/activitystreams#Public"}
		case "/posts/followers":
			document["to"] = []string{base + "/users/mara/followers"}
		case "/posts/direct":
			document["to"] = []string{"https://alice.example/users/alice"}
		default:
			writer.WriteHeader(http.StatusNotFound)
			return
		}

		_ = json.NewEncoder(writer).Encode(document)
	}))

	t.Cleanup(remote.Close)
	base = remote.URL

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	var ids []string

	for _, name := range []string{"public", "followers", "direct"} {
		newsItem := model.NewNewsItem()
		newsItem.UserID = alice.UserID
		newsItem.URL = base + "/posts/" + name
		newsItem.Origin.URL = base + "/users/mara"
		newsItem.Origin.Type = model.OriginTypePrimary
		newsItem.Origin.Label = "Mara"
		newsItem.PublishDate = time.Now().Unix()
		require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))
		ids = append(ids, newsItem.NewsItemID.Hex())
	}

	aliceToken := test.tokenFor(t, alice, "read")

	visibility := func(recorder *httptest.ResponseRecorder) map[string]string {

		var list []struct {
			ID         string `json:"id"`
			Visibility string `json:"visibility"`
		}

		require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &list))

		result := make(map[string]string, len(list))

		for _, entry := range list {
			result[entry.ID] = entry.Visibility
		}

		return result
	}

	forYou := visibility(test.forYou(http.MethodGet, aliceToken, ""))
	home := visibility(test.emissaryHome(aliceToken, ""))

	// The owner sees all three, marked by their audience, and home says the same
	require.Equal(t, map[string]string{ids[0]: "public", ids[1]: "private", ids[2]: "direct"}, forYou)
	require.Equal(t, home, forYou)

	// Nobody else reads any of them: not another user's token, and not another user's cursor
	bobToken := test.tokenFor(t, bob, "read")
	require.JSONEq(t, `[]`, test.forYou(http.MethodGet, bobToken, "").Body.String())

	for _, id := range ids {
		recorder := test.forYou(http.MethodGet, bobToken, "max_id="+id+"&min_id="+id+"&since_id="+id)
		require.JSONEq(t, `[]`, recorder.Body.String())
	}

	require.Equal(t, http.StatusUnauthorized, test.forYou(http.MethodGet, "", "").Code)
}

// An id of the user's own row works as a cursor: max_id pages to older rows and min_id and since_id to newer
// ones, always without the row itself.  (Another user's id is ignored, see TestForYou_OnlyTheTokenUsersItems.)
func TestForYou_OwnIDIsACursor(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")

	// ids[0] is the newest
	var ids []string

	for index := 0; index < 5; index++ {
		item := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Mara"})
		ids = append([]string{item.NewsItemID.Hex()}, ids...)
	}

	token := test.tokenFor(t, alice, "read")

	older := forYouIDs(forYouEntries(t, test.forYou(http.MethodGet, token, "max_id="+ids[2])))
	require.Equal(t, ids[3:], older)

	for _, parameter := range []string{"min_id", "since_id"} {
		newer := forYouIDs(forYouEntries(t, test.forYou(http.MethodGet, token, parameter+"="+ids[2])))
		require.ElementsMatch(t, ids[:2], newer, parameter)
	}

	// The oldest row as max_id leaves nothing, and the newest as min_id leaves nothing
	require.JSONEq(t, `[]`, test.forYou(http.MethodGet, token, "max_id="+ids[4]).Body.String())
	require.JSONEq(t, `[]`, test.forYou(http.MethodGet, token, "min_id="+ids[0]).Body.String())
}

// Every segment sends rel="next" only when an older row exists, however the feed divides into pages.  The
// boundary is a feed that is an exact multiple of the limit: the last page is full and has nothing behind it.
func TestSegments_NextLinkOnlyWhenMoreExists(t *testing.T) {

	test := newFollowTestServer(t)

	type route struct {
		name string
		spec func(publication primitive.ObjectID) forYouSpec
		get  func(token string, query string) *httptest.ResponseRecorder
	}

	person := primitive.NewObjectID()

	routes := []route{
		{
			"for you",
			func(primitive.ObjectID) forYouSpec {
				return forYouSpec{originType: model.OriginTypePrimary, label: "Mara", following: person}
			},
			func(token string, query string) *httptest.ResponseRecorder {
				return test.forYou(http.MethodGet, token, query)
			},
		},
		{
			"subscriptions",
			func(publication primitive.ObjectID) forYouSpec {
				return forYouSpec{originType: model.OriginTypePrimary, label: "Writer", following: publication, primaryIDs: []primitive.ObjectID{publication}}
			},
			func(token string, query string) *httptest.ResponseRecorder {
				return test.emissaryHome(token, "segment=subscriptions&"+query)
			},
		},
		{
			"home",
			func(primitive.ObjectID) forYouSpec {
				return forYouSpec{originType: model.OriginTypePrimary, label: "Mara", following: person}
			},
			func(token string, query string) *httptest.ResponseRecorder {
				return test.emissaryHome(token, query)
			},
		},
	}

	for _, route := range routes {
		t.Run(route.name, func(t *testing.T) {

			user := test.newUser(t, "reader"+strings.ReplaceAll(route.name, " ", ""))
			publication := test.newPublicationFollowing(t, user.UserID)

			for index := 0; index < 4; index++ {
				test.forYouItem(t, user.UserID, route.spec(publication))
			}

			token := test.tokenFor(t, user, "read")

			// Exactly the whole feed on one page: nothing behind it
			recorder := route.get(token, "limit=4")
			require.Len(t, forYouEntries(t, recorder), 4)
			require.Empty(t, nextLink(t, recorder), "a page that ends the feed has no next link")

			// One short of the feed: the fourth row is behind it
			recorder = route.get(token, "limit=3")
			require.Len(t, forYouEntries(t, recorder), 3)
			query := nextLink(t, recorder)
			require.NotEmpty(t, query)

			recorder = route.get(token, query)
			require.Len(t, forYouEntries(t, recorder), 1)
			require.Empty(t, nextLink(t, recorder))

			// Two full pages of two: the second ends the feed exactly
			recorder = route.get(token, "limit=2")
			require.Len(t, forYouEntries(t, recorder), 2)
			query = nextLink(t, recorder)
			require.NotEmpty(t, query)

			recorder = route.get(token, query)
			require.Len(t, forYouEntries(t, recorder), 2)
			require.Empty(t, nextLink(t, recorder), "the last full page has no next link")
		})
	}
}

// newBotFollowing gives the User a Following of an automated account that sends every signal a publication
// sends (a publication's account type, Subscribe, and Articles), so only its being a bot keeps it out of Subscriptions
func (test followTestServer) newBotFollowing(t *testing.T, userID primitive.ObjectID) primitive.ObjectID {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	following := model.NewFollowing()
	following.UserID = userID
	following.ProfileURL = "https://unreachable.invalid/@bot-" + following.FollowingID.Hex()
	following.AccountType = model.AccountTypeWriter
	following.Relation = model.FollowingRelationSubscribe
	following.HasArticles = true
	following.IsBot = true
	require.NoError(t, session.Collection("Following").Save(&following, "test"))

	return following.FollowingID
}

// A bot the reader follows shows up in For You, and never in Subscriptions, even when it would otherwise count as a
// publication.  A publication the reader follows is still in Subscriptions only.
func TestForYou_FollowedBotsAreOnlyInForYou(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bot := test.newBotFollowing(t, alice.UserID)
	publication := test.newPublicationFollowing(t, alice.UserID)

	post := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Weather bot", following: bot, primaryIDs: []primitive.ObjectID{bot}})
	reply := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeReply, label: "Weather bot", following: bot, primaryIDs: []primitive.ObjectID{bot}})
	boost := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypeAnnounce, label: "Weather bot", following: bot})
	writing := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Writer", following: publication, primaryIDs: []primitive.ObjectID{publication}})

	token := test.tokenFor(t, alice, "read")

	forYou := forYouIDs(forYouEntries(t, test.forYou(http.MethodGet, token, "")))
	subscriptions := homeIDs(homeEntries(t, test.emissaryHome(token, "segment=subscriptions")))

	require.ElementsMatch(t, []string{post.NewsItemID.Hex(), reply.NewsItemID.Hex(), boost.NewsItemID.Hex()}, forYou, "the bot's posts, replies and boosts are in For You")
	require.Equal(t, []string{writing.NewsItemID.Hex()}, subscriptions, "only the publication is in Subscriptions")
}

// A bot that the reader stops following as a bot (its Following no longer says so) is a publication again, which
// shows the bot flag is what decides.  The flag is read from the stored Following on each request.
func TestForYou_BotFlagDecidesTheTab(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	followingID := test.newBotFollowing(t, alice.UserID)
	post := test.forYouItem(t, alice.UserID, forYouSpec{originType: model.OriginTypePrimary, label: "Account", following: followingID, primaryIDs: []primitive.ObjectID{followingID}})
	token := test.tokenFor(t, alice, "read")

	require.Equal(t, []string{post.NewsItemID.Hex()}, forYouIDs(forYouEntries(t, test.forYou(http.MethodGet, token, ""))))
	require.Empty(t, homeEntries(t, test.emissaryHome(token, "segment=subscriptions")))

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	var following model.Following
	require.NoError(t, session.Collection("Following").Load(exp.Equal("_id", followingID), &following))
	following.IsBot = false
	require.NoError(t, session.Collection("Following").Save(&following, "test"))

	require.Empty(t, forYouEntries(t, test.forYou(http.MethodGet, token, "")))
	require.Equal(t, []string{post.NewsItemID.Hex()}, homeIDs(homeEntries(t, test.emissaryHome(token, "segment=subscriptions"))))
}

func homeIDs(entries []homeLabel) []string {

	result := make([]string, 0, len(entries))

	for _, entry := range entries {
		result = append(result, entry.ID)
	}

	return result
}

// Suggestion cards and starter packs hold accounts, never posts, so a followed bot's posts cannot be in them
func TestSuggestionCards_HoldNoFeedContent(t *testing.T) {

	statusType := reflect.TypeFor[object.Status]()

	var holdsStatus func(kind reflect.Type, seen map[reflect.Type]bool) bool

	holdsStatus = func(kind reflect.Type, seen map[reflect.Type]bool) bool {

		if kind == statusType {
			return true
		}

		if seen[kind] {
			return false
		}

		seen[kind] = true

		switch kind.Kind() {

		case reflect.Pointer, reflect.Slice, reflect.Array:
			return holdsStatus(kind.Elem(), seen)

		case reflect.Map:
			return holdsStatus(kind.Elem(), seen)

		case reflect.Struct:
			for index := range kind.NumField() {
				if holdsStatus(kind.Field(index).Type, seen) {
					return true
				}
			}
		}

		return false
	}

	for _, kind := range []reflect.Type{reflect.TypeFor[suggestionEntity](), reflect.TypeFor[starterPackEntity]()} {
		require.False(t, holdsStatus(kind, map[reflect.Type]bool{}), "%s must hold accounts only, never a post", kind)
	}

	require.True(t, holdsStatus(reflect.TypeFor[homeEntry](), map[reflect.Type]bool{}), "the check does find a post where there is one")
}
