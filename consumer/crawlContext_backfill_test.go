package consumer

/******************************************
 * Context Backfill Tests
 *
 * A fake remote server serves conversation contexts in every
 * shape the fediverse uses (oldest first, newest first, a
 * collection of activities, many pages), and the backfill reads
 * them over real HTTP.  cachingClient stands in for ascache,
 * which needs a database: it marks a repeated load as FromCache,
 * exactly as ascache does.  Underneath it is the bare ActivityPub
 * client, not the whole stack: the stack's normalizer costs over
 * 100ms a load here and would make the 1200-post test take minutes,
 * and it also turns a linked Create into its post, which would hide
 * the backfill's own handling of an activity it finds by link.
 ******************************************/

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/sherlock/activitypub"
	"github.com/stretchr/testify/require"
)

// pagedContextSize is the number of replies in the fake server's paged context.  It is larger
// than one task may read, by items and by pages, so the continuation is exercised.
const pagedContextSize = 1200

// pagedContextPageSize is the number of items on each page of the paged context
const pagedContextPageSize = 100

// offOriginPage is a page address on a server other than the context's
const offOriginPage = "https://elsewhere.invalid/context/page"

// contextFixture is a fake remote server, and the cache stand-in that loads from it
type contextFixture struct {
	server *httptest.Server
	client *cachingClient
}

// newContextFixture starts the fake remote server
func newContextFixture(t *testing.T) *contextFixture {

	t.Helper()

	if testing.Short() {
		t.Skip("integration test: starts an HTTP server")
	}

	fixture := &contextFixture{}
	fixture.server = httptest.NewServer(http.HandlerFunc(fixture.serve))
	t.Cleanup(fixture.server.Close)

	return fixture
}

// url returns the absolute URL of a path on the fake server
func (fixture *contextFixture) url(path string) string {
	return fixture.server.URL + path
}

// note returns the URL of a reply in the thread (0 is the top-level post)
func (fixture *contextFixture) note(index int) string {
	return fixture.url("/notes/" + strconv.Itoa(index))
}

// fetchCount returns how many times the backfill loaded a post past the cache, from the network
func (fixture *contextFixture) fetchCount(index int) int {
	fixture.client.mutex.Lock()
	defer fixture.client.mutex.Unlock()
	return fixture.client.misses[fixture.note(index)]
}

// serve answers every request the backfill makes
func (fixture *contextFixture) serve(w http.ResponseWriter, r *http.Request) {

	base := "http://" + r.Host
	noteURL := func(index int) string { return base + "/notes/" + strconv.Itoa(index) }

	var body mapof.Any

	switch path := r.URL.Path; {

	// The author, which the normalizer loads with each post
	case strings.HasPrefix(path, "/users/"):
		body = mapof.Any{
			"@context":          "https://www.w3.org/ns/activitystreams",
			"id":                base + path,
			"type":              "Person",
			"preferredUsername": strings.TrimPrefix(path, "/users/"),
			"inbox":             base + path + "/inbox",
		}

	// One post in the thread
	case strings.HasPrefix(path, "/notes/"):

		index, _ := strconv.Atoi(strings.TrimPrefix(path, "/notes/"))
		body = mapof.Any{
			"id":           base + path,
			"type":         "Note",
			"attributedTo": base + "/users/alice",
			"content":      "Post " + strconv.Itoa(index),
		}

		if index > 0 {
			body["inReplyTo"] = noteURL(index - 1)
		}

	// One Create activity, served alone (a bare link in a collection of activities)
	case strings.HasPrefix(path, "/activities/"):

		index, _ := strconv.Atoi(strings.TrimPrefix(path, "/activities/"))
		body = mapof.Any{
			"id":     base + path,
			"type":   "Create",
			"actor":  base + "/users/alice",
			"object": noteURL(index),
		}

	// FEP-f228: chronological, top-level post first
	case path == "/context/oldest":
		body = orderedCollection(base+path, noteURL(0), noteURL(1), noteURL(2), noteURL(3))

	// An older server: newest first, top-level post last
	case path == "/context/newest":
		body = orderedCollection(base+path, noteURL(3), noteURL(2), noteURL(1), noteURL(0))

	// A collection of activities (Streams, Hubzilla, Forte), embedded and linked, with an
	// activity that is not about a post at all
	case path == "/context/activities":
		body = orderedCollection(base+path,
			mapof.Any{"id": base + "/activities/0", "type": "Create", "actor": base + "/users/alice", "object": mapof.Any{"id": noteURL(0), "type": "Note"}},
			mapof.Any{"id": base + "/activities/1", "type": "Create", "actor": base + "/users/alice", "object": noteURL(1)},
			mapof.Any{"id": base + "/activities/1u", "type": "Update", "actor": base + "/users/alice", "object": noteURL(1)},
			base+"/activities/2",
			mapof.Any{"id": base + "/likes/9", "type": "Like", "actor": base + "/users/bob", "object": noteURL(9)},
			mapof.Any{"id": base + "/activities/3", "type": "Create", "actor": base + "/users/alice", "object": noteURL(3)},
		)

	// A context whose "first" page is on another server
	case path == "/context/offorigin-first":
		body = mapof.Any{
			"@context": "https://www.w3.org/ns/activitystreams",
			"id":       base + path,
			"type":     "OrderedCollection",
			"first":    offOriginPage + "/0",
		}

	// A context whose first page is its own, and whose "next" page is on another server
	case path == "/context/offorigin-next":
		body = mapof.Any{
			"@context": "https://www.w3.org/ns/activitystreams",
			"id":       base + path,
			"type":     "OrderedCollection",
			"first": mapof.Any{
				"type":         "OrderedCollectionPage",
				"orderedItems": []any{noteURL(1)},
				"next":         offOriginPage + "/1",
			},
		}

	// A long context, served in pages
	case path == "/context/paged":
		body = mapof.Any{
			"@context":   "https://www.w3.org/ns/activitystreams",
			"id":         base + path,
			"type":       "OrderedCollection",
			"totalItems": pagedContextSize,
			"first":      base + "/context/paged/page/0",
		}

	case strings.HasPrefix(path, "/context/paged/page/"):

		page, _ := strconv.Atoi(strings.TrimPrefix(path, "/context/paged/page/"))
		items := make([]any, 0, pagedContextPageSize)

		for index := range pagedContextPageSize {
			items = append(items, noteURL(page*pagedContextPageSize+index))
		}

		body = mapof.Any{
			"@context":     "https://www.w3.org/ns/activitystreams",
			"id":           base + path,
			"type":         "OrderedCollectionPage",
			"partOf":       base + "/context/paged",
			"orderedItems": items,
		}

		if (page+1)*pagedContextPageSize < pagedContextSize {
			body["next"] = base + "/context/paged/page/" + strconv.Itoa(page+1)
		}

	default:
		w.WriteHeader(http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/activity+json")
	_ = json.NewEncoder(w).Encode(body)
}

// orderedCollection builds an inline OrderedCollection
func orderedCollection(id string, items ...any) mapof.Any {
	return mapof.Any{
		"@context":     "https://www.w3.org/ns/activitystreams",
		"id":           id,
		"type":         "OrderedCollection",
		"totalItems":   len(items),
		"orderedItems": items,
	}
}

// cachingClient stands in for ascache: the first load of a URL reaches the network, and every
// later load is answered from memory and marked as coming from the cache
type cachingClient struct {
	inner  streams.Client
	mutex  sync.Mutex
	cache  map[string]mapof.Any
	misses map[string]int // Loads that went past the cache, by URL
}

// newCachingClient returns the cache stand-in for a fixture, and registers it there
func newCachingClient(fixture *contextFixture) *cachingClient {
	inner := activitypub.New(activitypub.WithUserAgent("emissary-test"), activitypub.WithAllowPrivateIPs(true))
	client := &cachingClient{inner: inner, cache: map[string]mapof.Any{}, misses: map[string]int{}}
	fixture.client = client
	return client
}

func (client *cachingClient) SetRootClient(streams.Client) {}

func (client *cachingClient) Save(streams.Document) error { return nil }

func (client *cachingClient) Delete(string) error { return nil }

func (client *cachingClient) Load(url string, options ...any) (streams.Document, error) {

	client.mutex.Lock()
	cached, isCached := client.cache[url]
	client.mutex.Unlock()

	if isCached {
		header := http.Header{}
		header.Set(ascache.HeaderHannibalCache, "true")
		return streams.NewDocument(cached, streams.WithClient(client), streams.WithHTTPHeader(header)), nil
	}

	client.mutex.Lock()
	client.misses[url]++
	client.mutex.Unlock()

	document, err := client.inner.Load(url, options...)

	if err != nil {
		return document, err
	}

	client.mutex.Lock()
	client.cache[url] = document.Map()
	client.mutex.Unlock()

	return streams.NewDocument(document.Map(), streams.WithClient(client)), nil
}

// newBackfill returns a backfill through the caching client, and the URLs it would retry
func newBackfill(client streams.Client) (contextBackfill, *[]string) {

	retries := make([]string, 0)

	return contextBackfill{
		client: client,
		retry:  func(url string) { retries = append(retries, url) },
	}, &retries
}

// loadContext loads a context collection through the client, as CrawlContext does
func loadContext(t *testing.T, client streams.Client, url string) streams.Document {

	t.Helper()

	context, err := client.Load(url)
	require.NoError(t, err)

	outcome, _ := classifyContext(context, err)
	require.Equal(t, contextOutcomeBackfill, outcome)

	return context
}

// requireBackfilledReplies checks that the cached top-level post was not fetched again, and
// that every reply was fetched exactly once
func requireBackfilledReplies(t *testing.T, fixture *contextFixture, replies ...int) {

	t.Helper()

	require.Equal(t, 1, fixture.fetchCount(0), "the top-level post was already cached, and is never fetched again")

	for _, index := range replies {
		require.Equal(t, 1, fixture.fetchCount(index), "reply %d is backfilled once", index)
	}
}

// A compliant FEP-f228 context lists the top-level post first.  That post is usually cached
// already, and the crawl used to stop at the first cached item, so it backfilled nothing.
func TestIntegration_ContextBackfill_OldestFirst(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)

	// The crawl starts from a post this server already holds
	_, err := client.Load(fixture.note(0))
	require.NoError(t, err)

	backfill, retries := newBackfill(client)
	_, more := backfill.run(loadContext(t, client, fixture.url("/context/oldest")), contextCursor{})

	require.False(t, more)
	require.Empty(t, *retries)
	requireBackfilledReplies(t, fixture, 1, 2, 3)
}

// An older server's newest-first context is read whole too, cached post last
func TestIntegration_ContextBackfill_NewestFirst(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)

	_, err := client.Load(fixture.note(0))
	require.NoError(t, err)

	backfill, retries := newBackfill(client)
	_, more := backfill.run(loadContext(t, client, fixture.url("/context/newest")), contextCursor{})

	require.False(t, more)
	require.Empty(t, *retries)
	requireBackfilledReplies(t, fixture, 1, 2, 3)
}

// A cached reply in the middle of a context is passed over, never a reason to stop
func TestIntegration_ContextBackfill_CachedItemsAreSkipped(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)

	for _, index := range []int{0, 2} {
		_, err := client.Load(fixture.note(index))
		require.NoError(t, err)
	}

	backfill, _ := newBackfill(client)
	backfill.run(loadContext(t, client, fixture.url("/context/oldest")), contextCursor{})

	require.Equal(t, 1, fixture.fetchCount(2), "a cached reply is not fetched again")
	require.Equal(t, 1, fixture.fetchCount(3), "the replies after it are still backfilled")
}

// A collection of activities backfills each Create's or Update's post, embedded or linked, and
// ignores activities about something else
func TestIntegration_ContextBackfill_Activities(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)

	_, err := client.Load(fixture.note(0))
	require.NoError(t, err)

	backfill, retries := newBackfill(client)
	_, more := backfill.run(loadContext(t, client, fixture.url("/context/activities")), contextCursor{})

	require.False(t, more)
	require.Empty(t, *retries)
	requireBackfilledReplies(t, fixture, 1, 2, 3)
	require.Zero(t, fixture.fetchCount(9), "a Like's object is not part of the thread")

	// The posts, not the embedded activities, are what the cache holds
	client.mutex.Lock()
	defer client.mutex.Unlock()
	require.NotContains(t, client.cache, fixture.url("/activities/0"))
	require.NotContains(t, client.cache, fixture.url("/activities/1"))
}

// "contextHistory" (a collection of activities) is read before "context"
func TestContextCollectionIDs(t *testing.T) {

	both := streams.NewDocument(mapof.Any{"context": "https://a.example/context", "contextHistory": "https://a.example/history"})
	require.Equal(t, []string{"https://a.example/history", "https://a.example/context"}, contextCollectionIDs(both))

	contextOnly := streams.NewDocument(mapof.Any{"context": "https://a.example/context"})
	require.Equal(t, []string{"https://a.example/context"}, contextCollectionIDs(contextOnly))

	same := streams.NewDocument(mapof.Any{"context": "https://a.example/context", "contextHistory": "https://a.example/context"})
	require.Equal(t, []string{"https://a.example/context"}, contextCollectionIDs(same))

	require.Empty(t, contextCollectionIDs(streams.NewDocument(mapof.Any{})))
}

// One task reads at most contextCrawlMaxItems items and contextCrawlMaxPages pages, then hands
// on a cursor; following the cursors reads every item exactly once
func TestIntegration_ContextBackfill_CapAndCursor(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)

	_, err := client.Load(fixture.note(0))
	require.NoError(t, err)

	backfill, retries := newBackfill(client)
	cursor := contextCursor{}
	rounds := 0

	for {
		// Each round is a new task: it loads the context again, and resumes from its cursor
		context := loadContext(t, client, fixture.url("/context/paged"))

		before := len(client.cache)
		next, more := backfill.run(context, cursor)
		read := len(client.cache) - before

		require.LessOrEqual(t, read, contextCrawlMaxItems+contextCrawlMaxPages, "one task's work is bounded")
		rounds++

		if !more {
			break
		}

		require.Equal(t, cursor.Round+1, next.Round)
		require.NotEmpty(t, next.Page, "these pages have ids, so the cursor names one")

		// The cursor survives the task's arguments
		cursor = contextCursorFromArgs(next.args("local.example", fixture.note(0)))
		require.Equal(t, next, cursor)

		require.Less(t, rounds, contextCrawlMaxRounds, "the chain ends")
	}

	require.Equal(t, 3, rounds, "1200 items at 500 a task")
	require.Empty(t, *retries)

	for index := 1; index < pagedContextSize; index++ {
		require.Equal(t, 1, fixture.fetchCount(index), "item %d is read exactly once across the tasks", index)
	}
}

// A cursor written into a task's arguments reads back the same, and defaults to the start
func TestContextCursor_Args(t *testing.T) {

	cursor := contextCursor{Page: "https://a.example/page/3", Skip: 42, Round: 2}
	args := cursor.args("local.example", "https://a.example/notes/1")

	require.Equal(t, "local.example", args.GetString("hostname"))
	require.Equal(t, "https://a.example/notes/1", args.GetString("url"))
	require.Equal(t, cursor, contextCursorFromArgs(args))

	require.Equal(t, contextCursor{}, contextCursorFromArgs(mapof.Any{"url": "https://a.example/notes/1"}))
	require.Equal(t, contextCursor{}, contextCursorFromArgs(mapof.Any{"contextSkip": -5, "contextRound": -1}), "negative values are clamped")
}

// An item that fails to load is retried later, and does not stop the rest of the context
func TestIntegration_ContextBackfill_FailedItemIsRetried(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)

	missing := fixture.url("/missing/1")
	context := streams.NewDocument(orderedCollection(fixture.url("/context/inline"), missing, fixture.note(1)), streams.WithClient(client))

	backfill, retries := newBackfill(client)
	backfill.run(context, contextCursor{})

	require.Equal(t, []string{missing}, *retries)
	require.Equal(t, 1, fixture.fetchCount(1))
	require.True(t, slices.Contains(*retries, missing))
}

// A context's pages are read only from its own origin: a "first", "next", or resumed page on another
// server is never requested, so a context cannot make this server fetch pages elsewhere for it
func TestIntegration_ContextBackfill_PagesStayOnTheContextsOrigin(t *testing.T) {

	fixture := newContextFixture(t)
	client := newCachingClient(fixture)
	backfill, _ := newBackfill(client)

	// "first" on another server: nothing is read past the header
	context := loadContext(t, client, fixture.url("/context/offorigin-first"))
	_, more := backfill.run(context, contextCursor{})
	require.False(t, more)
	require.Zero(t, client.misses[offOriginPage+"/0"])

	// "next" on another server: the context's own page is read, and the crawl stops there
	context = loadContext(t, client, fixture.url("/context/offorigin-next"))
	_, more = backfill.run(context, contextCursor{})
	require.False(t, more)
	require.Equal(t, 1, fixture.fetchCount(1))
	require.Zero(t, client.misses[offOriginPage+"/1"])

	// A resumed cursor naming a page on another server reads nothing
	_, more = backfill.run(context, contextCursor{Page: offOriginPage + "/2", Round: 1})
	require.False(t, more)
	require.Zero(t, client.misses[offOriginPage+"/2"])
}
