package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// serveStatuses sends statuses through the response serializer, which is where the content gets cleaned, and
// reads back what a client would receive.
func serveStatuses(t *testing.T, route string, statuses []object.Status) []object.Status {

	t.Helper()

	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, route, nil), recorder)
	ctx.SetPath(route)
	require.NoError(t, JSONSerializer{}.Serialize(ctx, statuses, ""))

	var result []object.Status
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))

	return result
}

// A local Note that starts with the mark is cleaned as a Note by the two routes that list local posts.  The
// strip in tootStream is what keeps the mark out of the cleaner, so these fail if it is taken out.
func TestForgedMark_LocalNote_ThroughRoutes(t *testing.T) {

	server := newFollowTestServer(t)
	alice := domainOwner(server.newUser(t, "alice"))
	server.publicPostWith(t, alice.UserID, "forged", forgedBody)

	t.Run("public timeline", func(t *testing.T) {
		statuses, _, err := GetTimeline_Public(server.server)(alice, txn.GetTimeline_Public{Host: server.hostname})
		require.NoError(t, err)
		require.Len(t, statuses, 1)
		require.NotContains(t, statuses[0].Content, "\uE002", "the builder removes the mark before the cleaner runs")

		served := serveStatuses(t, "/api/v1/timelines/public", statuses)
		require.Len(t, served, 1)
		requireStrict(t, served[0].Content)
	})

	t.Run("account statuses", func(t *testing.T) {
		statuses, _, err := GetAccount_Statuses(server.server)(alice, txn.GetAccount_Statuses{Host: server.hostname, ID: alice.UserID.Hex()})
		require.NoError(t, err)
		require.Len(t, statuses, 1)
		require.NotContains(t, statuses[0].Content, "\uE002")

		served := serveStatuses(t, "/api/v1/accounts/"+alice.UserID.Hex()+"/statuses", statuses)
		require.Len(t, served, 1)
		requireStrict(t, served[0].Content)
	})
}

// forgedRemote serves an actor and three posts: a Note and an Article that start with the mark, and an
// Article that does not.  It returns the actor's URL and the post URLs, keyed by name.
func forgedRemote(t *testing.T) (string, map[string]string) {

	t.Helper()

	var base string

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {

		writer.Header().Set("Content-Type", "application/activity+json")

		post := func(kind string, body string) map[string]any {
			return map[string]any{
				"id":           base + request.URL.Path,
				"type":         kind,
				"attributedTo": base + "/users/author",
				"published":    "2026-09-18T09:00:00Z",
				"to":           []string{"https://www.w3.org/ns/activitystreams#Public"},
				"content":      body,
			}
		}

		var document map[string]any

		switch request.URL.Path {
		case "/users/author":
			document = map[string]any{
				"id":                base + "/users/author",
				"type":              "Person",
				"preferredUsername": "author",
				"name":              "Author",
				"inbox":             base + "/users/author/inbox",
				"outbox":            base + "/users/author/outbox",
			}
		case "/posts/forged-note":
			document = post("Note", forgedBody)
		case "/posts/forged-article":
			document = post("Article", forgedBody)
		case "/posts/article":
			document = post("Article", longFormBody)
		default:
			writer.WriteHeader(http.StatusNotFound)
			return
		}

		document["@context"] = "https://www.w3.org/ns/activitystreams"
		_ = json.NewEncoder(writer).Encode(document)
	}))

	t.Cleanup(remote.Close)
	base = remote.URL

	return base + "/users/author", map[string]string{
		"forged note":    base + "/posts/forged-note",
		"forged article": base + "/posts/forged-article",
		"article":        base + "/posts/article",
	}
}

// A remote Note that starts with the mark is cleaned as a Note on the home timeline, and a real Article on the
// same route keeps its headings, pictures and tables.  The strip in newsItemToStatus is what keeps the mark out
// of the cleaner for the Note, so this fails if it is taken out.
func TestForgedMark_RemoteNote_ThroughHomeTimeline(t *testing.T) {

	server := newFollowTestServer(t)
	alice := server.newUser(t, "alice")
	actorURL, posts := forgedRemote(t)

	session, cancel, err := server.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	for _, postURL := range posts {
		newsItem := model.NewNewsItem()
		newsItem.UserID = alice.UserID
		newsItem.URL = postURL
		newsItem.Origin.URL = actorURL
		newsItem.Origin.Type = model.OriginTypePrimary
		newsItem.PublishDate = time.Now().Unix()
		require.NoError(t, server.domain.NewsFeed().Save(session, &newsItem, "test"))
	}

	statuses, _, err := GetTimeline_Home(server.server)(alice, txn.GetTimeline_Home{Host: server.hostname})
	require.NoError(t, err)
	require.Len(t, statuses, len(posts))

	served := serveStatuses(t, "/api/v1/timelines/home", statuses)
	require.Len(t, served, len(posts))

	byURL := make(map[string]object.Status, len(served))

	for _, status := range served {
		byURL[status.URI] = status
	}

	requireStrict(t, byURL[posts["forged note"]].Content)
	require.Equal(t, longFormCleaned, byURL[posts["article"]].Content, "a real Article keeps its structure")
	require.Equal(t, longFormCleaned, byURL[posts["forged article"]].Content, "a typed mark adds nothing to an Article, and is not shown")
}
