package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// homeLabel is the part of an entry the label tests read
type homeLabel struct {
	ID         string `json:"id"`
	Collection *struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	} `json:"collection"`
}

// homeNewsItem puts a post on a User's feed.  The post lives on a host that cannot be reached, so the entry is
// built from the NewsItem alone, which is all these tests read.
func (test followTestServer) homeNewsItem(t *testing.T, userID primitive.ObjectID, name string, collectionIDs ...string) model.NewsItem {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	newsItem := model.NewNewsItem()
	newsItem.UserID = userID
	newsItem.URL = "https://unreachable.invalid/posts/" + name + "-" + newsItem.NewsItemID.Hex()
	newsItem.Origin.URL = "https://unreachable.invalid/users/" + name
	newsItem.Origin.Type = model.OriginTypeCollection
	newsItem.PublishDate = time.Now().Unix()
	newsItem.AddCollectionIDs(collectionIDs...)

	require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))

	return newsItem
}

func (test followTestServer) emissaryHome(token string, query string) *httptest.ResponseRecorder {
	return test.call(GetEmissaryTimeline_Home(test.server), http.MethodGet, "/api/v1/emissary/timelines/home?"+query, token, "")
}

// homeEntries reads the entries of an answer
func homeEntries(t *testing.T, recorder *httptest.ResponseRecorder) []homeLabel {

	t.Helper()
	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())

	var entries []homeLabel
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &entries))

	return entries
}

// setRecommendsName names an owner's list
func (test followTestServer) setRecommendsName(t *testing.T, owner model.User, name string) {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	require.NoError(t, test.domain.User().LoadByID(session, owner.UserID, &owner))
	owner.RecommendsName = name
	require.NoError(t, test.domain.User().Save(session, &owner, "test"))
}

func TestEmissaryHomeTimeline_Refusals(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")

	// No token
	recorder := test.emissaryHome("", "")
	require.Equal(t, http.StatusUnauthorized, recorder.Code)

	// A token that cannot read statuses
	recorder = test.emissaryHome(test.tokenFor(t, alice, "write:statuses read:accounts"), "")
	require.Equal(t, http.StatusForbidden, recorder.Code)

	// Either read scope is enough
	for _, scope := range []string{"read", "read:statuses"} {
		recorder = test.emissaryHome(test.tokenFor(t, alice, scope), "")
		require.Equal(t, http.StatusOK, recorder.Code, scope)
		require.JSONEq(t, `[]`, recorder.Body.String())
		require.Equal(t, "private, no-store", recorder.Header().Get("Cache-Control"))
	}
}

func TestEmissaryHomeTimeline_Labels(t *testing.T) {

	test := newFollowTestServer(t)

	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")

	named := test.newPublication(t, "namedowner", true)
	unnamed := test.newPublication(t, "unnamedowner", true)
	hidden := test.newPublication(t, "hiddenowner", true)
	test.setRecommendsName(t, named, "Who we read")
	test.setRecommendsName(t, hidden, "Secret reading list")

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	// Alice saved two Collections and not the third
	for _, owner := range []model.User{named, unnamed} {
		_, _, err := test.domain.SavedCollection().Save(session, alice.UserID, owner.UserID.Hex())
		require.NoError(t, err)
	}

	namedID, unnamedID, hiddenID := named.UserID.Hex(), unnamed.UserID.Hex(), hidden.UserID.Hex()

	plain := test.homeNewsItem(t, alice.UserID, "plain")
	viaNamed := test.homeNewsItem(t, alice.UserID, "named", namedID)
	viaUnnamed := test.homeNewsItem(t, alice.UserID, "unnamed", unnamedID)
	viaUnsaved := test.homeNewsItem(t, alice.UserID, "unsaved", hiddenID)
	viaBoth := test.homeNewsItem(t, alice.UserID, "both", hiddenID, namedID)

	// Bob saved nothing, but his copy of a post names Alice's Collection
	bobsPost := test.homeNewsItem(t, bob.UserID, "bobs", namedID)

	aliceBody := test.emissaryHome(test.tokenFor(t, alice, "read"), "")
	entries := homeEntries(t, aliceBody)
	require.Len(t, entries, 5)

	byID := map[string]homeLabel{}

	for _, entry := range entries {
		byID[entry.ID] = entry
	}

	require.Nil(t, byID[plain.NewsItemID.Hex()].Collection, "a post no Collection brought has none")
	require.Nil(t, byID[viaUnsaved.NewsItemID.Hex()].Collection, "an unsaved Collection is never named")

	got := byID[viaNamed.NewsItemID.Hex()].Collection
	require.NotNil(t, got)
	require.Equal(t, namedID, got.ID)
	require.Equal(t, "Who we read", got.Name)

	got = byID[viaUnnamed.NewsItemID.Hex()].Collection
	require.NotNil(t, got)
	require.Equal(t, unnamedID, got.ID)
	require.Equal(t, "unnamedowner", got.Name, "the owner's name stands in when the list has none")

	got = byID[viaBoth.NewsItemID.Hex()].Collection
	require.NotNil(t, got)
	require.Equal(t, namedID, got.ID, "only the saved one of two is named")

	// Neither the id nor the name of a Collection Alice has not saved appears anywhere in her answer
	require.NotContains(t, aliceBody.Body.String(), hiddenID)
	require.NotContains(t, aliceBody.Body.String(), "Secret reading list")

	// Bob sees his own post only, and Alice's save does not label it
	bobBody := test.emissaryHome(test.tokenFor(t, bob, "read:statuses"), "")
	bobEntries := homeEntries(t, bobBody)
	require.Len(t, bobEntries, 1)
	require.Equal(t, bobsPost.NewsItemID.Hex(), bobEntries[0].ID)
	require.Nil(t, bobEntries[0].Collection)
	require.NotContains(t, bobBody.Body.String(), "Who we read")
	require.NotContains(t, bobBody.Body.String(), namedID)

	// A user id in the request changes nothing: the token decides
	other := test.emissaryHome(test.tokenFor(t, bob, "read"), "user_id="+alice.UserID.Hex()+"&account_id="+alice.UserID.Hex())
	require.Len(t, homeEntries(t, other), 1)

	// Once Alice unsaves, the label is gone from the next read
	require.NoError(t, test.domain.SavedCollection().Unsave(session, alice.UserID, namedID))
	after := test.emissaryHome(test.tokenFor(t, alice, "read"), "")
	require.NotContains(t, after.Body.String(), "Who we read")
}

// A post that arrived by a Following and also by a Collection is one row, so it is one entry
func TestEmissaryHomeTimeline_OneEntryPerPost(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	owner := test.newPublication(t, "listowner", true)

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	_, _, err = test.domain.SavedCollection().Save(session, alice.UserID, owner.UserID.Hex())
	require.NoError(t, err)

	newsItem := test.homeNewsItem(t, alice.UserID, "both", owner.UserID.Hex())
	newsItem.FollowingID = primitive.NewObjectID()
	newsItem.Origin.Type = model.OriginTypePrimary
	require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))

	entries := homeEntries(t, test.emissaryHome(test.tokenFor(t, alice, "read"), ""))
	require.Len(t, entries, 1)
	require.NotNil(t, entries[0].Collection)
	require.Equal(t, owner.UserID.Hex(), entries[0].Collection.ID)
}

func TestEmissaryHomeTimeline_Paging(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")
	owner := test.newPublication(t, "listowner", true)

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	_, _, err = test.domain.SavedCollection().Save(session, alice.UserID, owner.UserID.Hex())
	require.NoError(t, err)

	expected := make([]string, 0, 5)

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		var item model.NewsItem

		if name == "b" || name == "d" {
			item = test.homeNewsItem(t, alice.UserID, name, owner.UserID.Hex())
		} else {
			item = test.homeNewsItem(t, alice.UserID, name)
		}

		// Bob's posts sit between Alice's, and must never fill one of her pages
		test.homeNewsItem(t, bob.UserID, name)

		expected = append([]string{item.NewsItemID.Hex()}, expected...)
	}

	token := test.tokenFor(t, alice, "read")
	seen := []string{}
	query := "limit=2"

	for page := 0; page < 10; page++ {

		recorder := test.emissaryHome(token, query)
		entries := homeEntries(t, recorder)

		require.NotEmpty(t, entries, "a next link is only sent when there is another page")
		require.LessOrEqual(t, len(entries), 2)

		for _, entry := range entries {
			seen = append(seen, entry.ID)
		}

		// The Link is absolute, keeps the limit, and carries the same cursors the home timeline does
		link := recorder.Header().Get("Link")
		require.True(t, strings.HasPrefix(link, "<http://localhost/api/v1/emissary/timelines/home?"), link)
		require.Contains(t, link, `rel="prev"`)

		// The last page holds the one post left over, and does not point at another
		if !strings.Contains(link, `rel="next"`) {
			require.Len(t, entries, 1)
			break
		}

		next := link[1:strings.Index(link, ">")]
		parsed, err := url.Parse(next)
		require.NoError(t, err)
		require.Equal(t, "2", parsed.Query().Get("limit"))
		require.NotEmpty(t, parsed.Query().Get("max_id"))
		query = parsed.RawQuery
	}

	// Every post exactly once, newest first, with no gaps
	require.Equal(t, expected, seen)

	// The Mastodon route pages the same posts, so the two never disagree
	mastodonPage := mastodonHomeIDs(t, test, alice, 2)
	require.Equal(t, expected[:2], mastodonPage)
}

// mastodonHomeIDs reads the ids GET /api/v1/timelines/home gives for the User
func mastodonHomeIDs(t *testing.T, test followTestServer, user model.Authorization, limit int64) []string {

	t.Helper()

	statuses, _, err := GetTimeline_Home(test.server)(user, txn.GetTimeline_Home{Host: test.hostname, Limit: limit})
	require.NoError(t, err)

	result := make([]string, 0, len(statuses))

	for _, status := range statuses {
		result = append(result, status.ID)
	}

	return result
}

// hostileRemote serves an actor and a post that carry a payload in every field a client shows, and returns
// the URLs of both
func hostileRemote(t *testing.T) (string, string) {

	t.Helper()

	var base string

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {

		writer.Header().Set("Content-Type", "application/activity+json")

		var document map[string]any

		switch request.URL.Path {

		case "/users/mallory":
			document = map[string]any{
				"id":                base + "/users/mallory",
				"type":              "Person",
				"preferredUsername": "mallory",
				"name":              "Mallory\u202e" + `<script>alert("name")</script>`,
				"summary":           `<p>bio</p><iframe src="https://evil.example"></iframe>`,
				"url":               "javascript:alert('url')",
				"icon":              map[string]any{"type": "Image", "url": "javascript:alert('icon')"},
				"inbox":             base + "/users/mallory/inbox",
				"outbox":            base + "/users/mallory/outbox",
			}

		case "/posts/1":
			document = map[string]any{
				"id":           base + "/posts/1",
				"type":         "Note",
				"attributedTo": base + "/users/mallory",
				"published":    "2026-09-18T09:00:00Z",
				"to":           []string{"https://www.w3.org/ns/activitystreams#Public"},
				"summary":      `<b>cw</b><script>alert("cw")</script>`,
				"content": `<p>hello<br>world <a href="` + base + `/tags/go" class="mention hashtag" rel="tag">#<span>go</span></a></p>` +
					`<script>alert("content")</script><img src=x onerror="alert('img')"><a href="javascript:alert('link')">x</a>` +
					`<svg onload="alert('svg')"></svg><style>p{}</style>`,
				"tag":        []any{map[string]any{"type": "Hashtag", "name": "#go", "href": base + "/tags/go"}},
				"attachment": []any{map[string]any{"type": "Document", "mediaType": "image/png", "url": base + "/m.png", "name": `alt<script>alert("alt")</script>`}},
			}

		default:
			writer.WriteHeader(http.StatusNotFound)
			return
		}

		document["@context"] = "https://www.w3.org/ns/activitystreams"
		_ = json.NewEncoder(writer).Encode(document)
	}))

	t.Cleanup(remote.Close)
	base = remote.URL

	return base + "/users/mallory", base + "/posts/1"
}

// Both home routes clean what a remote server sent before it reaches the client
func TestHomeTimelines_CleanRemoteContent(t *testing.T) {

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
	newsItem.PublishDate = time.Now().Unix()
	require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))

	// GET /api/v1/timelines/home is served by toot-echo, which hands the result to echo's serializer
	statuses, _, err := GetTimeline_Home(test.server)(alice, txn.GetTimeline_Home{Host: test.hostname})
	require.NoError(t, err)
	require.Len(t, statuses, 1)
	require.Contains(t, statuses[0].Content, "<img", "the post is handed over with the markup it arrived with")

	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/timelines/home", nil), recorder)
	ctx.SetPath("/api/v1/timelines/home")
	require.NoError(t, JSONSerializer{}.Serialize(ctx, statuses, ""))

	bodies := map[string]string{
		"/api/v1/timelines/home":          recorder.Body.String(),
		"/api/v1/emissary/timelines/home": test.emissaryHome(test.tokenFor(t, alice, "read"), "").Body.String(),
	}

	for route, body := range bodies {
		t.Run(route, func(t *testing.T) {

			requireClean(t, body)
			require.NotContains(t, body, "<svg")
			require.NotContains(t, body, "<style")

			var entries []object.Status
			require.NoError(t, json.Unmarshal([]byte(body), &entries))
			require.Len(t, entries, 1)

			status := entries[0]
			require.Regexp(t, `^<p>hello<br/?>world `, status.Content)
			require.Contains(t, status.Content, `class="mention hashtag"`)
			require.Contains(t, status.Content, `rel="tag nofollow noreferrer noopener"`)
			require.Equal(t, "cw", status.SpoilerText)
			require.Equal(t, "Mallory", status.Account.DisplayName)
			require.Contains(t, status.Account.Note, "bio")
			require.Len(t, status.MediaAttachments, 1)
			require.Equal(t, "alt", status.MediaAttachments[0].Description)
		})
	}
}
