package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/remote"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run the saved Collection reader against the local replica set, with fake servers from httptest
// standing in for other servers' outboxes.  They skip without a replica set.  The fake servers answer in the shape
// the client stack yields (a post carries a `visibility` word and an expanded attributedTo, a Create has already
// been unwrapped), since the stack itself is not part of what is tested here.  Loads go through the same `remote`
// transport the stack uses, so status codes, Retry-After and the private address guard behave as they do for real.

// fedServer is a fake remote server that counts the requests it gets, by path
type fedServer struct {
	*httptest.Server
	lock   sync.Mutex
	hits   map[string]int
	routes map[string]http.HandlerFunc
	done   chan struct{}
	delay  time.Duration // How long every request is held before it is answered
}

func newFedServer(t *testing.T) *fedServer {

	t.Helper()

	fed := &fedServer{hits: make(map[string]int), routes: make(map[string]http.HandlerFunc), done: make(chan struct{})}

	fed.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

		key := r.URL.Path

		if r.URL.RawQuery != "" {
			key += "?" + r.URL.RawQuery
		}

		fed.lock.Lock()
		fed.hits[key]++
		handler := fed.routes[key]
		delay := fed.delay
		fed.lock.Unlock()

		if delay > 0 {
			time.Sleep(delay)
		}

		if handler == nil {
			http.NotFound(w, r)
			return
		}

		handler(w, r)
	}))

	t.Cleanup(func() {
		close(fed.done) // frees any handler that is holding a request open
		fed.Close()
	})

	return fed
}

// slow holds every later request for the given time before answering it
func (fed *fedServer) slow(delay time.Duration) {
	fed.lock.Lock()
	defer fed.lock.Unlock()
	fed.delay = delay
}

// handle answers a path (with its query, when it has one) with a handler
func (fed *fedServer) handle(path string, handler http.HandlerFunc) {
	fed.lock.Lock()
	defer fed.lock.Unlock()
	fed.routes[path] = handler
}

// serve answers a path with a JSON document
func (fed *fedServer) serve(path string, value mapof.Any) {
	fed.handle(path, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/activity+json")
		_, _ = w.Write([]byte(toJSON(value)))
	})
}

// status answers a path with a bare status code, and the headers given
func (fed *fedServer) status(path string, code int, headers map[string]string) {
	fed.handle(path, func(w http.ResponseWriter, r *http.Request) {
		for key, value := range headers {
			w.Header().Set(key, value)
		}
		w.WriteHeader(code)
	})
}

// hitsFor returns how many requests a path got
func (fed *fedServer) hitsFor(path string) int {
	fed.lock.Lock()
	defer fed.lock.Unlock()
	return fed.hits[path]
}

// total returns how many requests the server got
func (fed *fedServer) total() int {
	fed.lock.Lock()
	defer fed.lock.Unlock()

	count := 0

	for _, hits := range fed.hits {
		count += hits
	}

	return count
}

// actorID returns the id of one of the server's accounts
func (fed *fedServer) actorID(name string) string {
	return fed.URL + "/users/" + name
}

// toJSON writes a map as JSON, without a codec that would be one more thing to fail in a test
func toJSON(value any) string {

	switch typed := value.(type) {

	case mapof.Any:
		return toJSON(map[string]any(typed))

	case map[string]any:
		keys := make([]string, 0, len(typed))

		for key := range typed {
			keys = append(keys, key)
		}

		slices.Sort(keys)
		parts := make([]string, 0, len(keys))

		for _, key := range keys {
			parts = append(parts, strconv.Quote(key)+":"+toJSON(typed[key]))
		}

		return "{" + strings.Join(parts, ",") + "}"

	case []string:
		parts := make([]string, 0, len(typed))

		for _, item := range typed {
			parts = append(parts, strconv.Quote(item))
		}

		return "[" + strings.Join(parts, ",") + "]"

	case []any:
		parts := make([]string, 0, len(typed))

		for _, item := range typed {
			parts = append(parts, toJSON(item))
		}

		return "[" + strings.Join(parts, ",") + "]"

	case string:
		return strconv.Quote(typed)

	case int:
		return strconv.Itoa(typed)

	case bool:
		return strconv.FormatBool(typed)

	case nil:
		return "null"
	}

	panic(fmt.Sprintf("toJSON: unsupported %T", value))
}

// readerPostSpec describes one outbox item the fake server holds
type readerPostSpec struct {
	name       string        // Path under the actor's /posts/
	age        time.Duration // How long before the harness clock it was published (negative for the future)
	visibility string        // "" means "public"
	replyTo    string
	kind       string // "" means Note; "Announce" makes a boost
	author     string // "" means the account itself
	itemID     string // "" means the post's own id; set to put the item on another origin
}

// readerHarness is the reader, wired by hand to one throwaway database
type readerHarness struct {
	t            *testing.T
	database     *mongo.Database
	fixture      membershipFixture
	server       data.Server
	reader       *CollectionReader
	following    *Following
	settings     model.SavedCollectionReaderSettings
	clock        time.Time
	allowPrivate bool
	loadTimeout  time.Duration
	owners       map[string]primitive.ObjectID
	savers       map[string]primitive.ObjectID
}

func newReaderHarness(t *testing.T) *readerHarness {

	t.Helper()

	database := newDomainTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, indexsync.SavedCollection(ctx, database))
	require.NoError(t, indexsync.CollectionMember(ctx, database))
	require.NoError(t, indexsync.NewsFeed(ctx, database))

	harness := &readerHarness{
		t:            t,
		database:     database,
		fixture:      membershipFixture{t: t, database: database},
		server:       mongodb.NewServer(database),
		settings:     model.SavedCollectionReaderSettings{Enabled: true, MaxMembers: 30, MaxPerHost: 5, MaxPages: 2, MaxItems: 20, MaxSaved: 10},
		clock:        time.Now(),
		allowPrivate: true,
		loadTimeout:  5 * time.Second,
		owners:       make(map[string]primitive.ObjectID),
		savers:       make(map[string]primitive.ObjectID),
	}

	userService := &User{}
	recommendation := &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: suggestionTestHost}
	saved := &SavedCollection{userService: userService, recommendationService: recommendation}

	newsFeed := NewNewsFeed()
	newsFeed.folderService = &Folder{}
	rule := NewRule()

	harness.following = &Following{newsFeedService: &newsFeed, ruleService: &rule, host: suggestionTestHost, hostname: "local.example.com"}

	harness.reader = &CollectionReader{
		savedCollectionService: saved,
		userService:            userService,
		suggestionService:      newSuggestionTestService(nil),
		followingService:       harness.following,
		remoteProfileService:   &RemoteProfile{},
		hostname:               "local.example.com",
		settings:               func() model.SavedCollectionReaderSettings { return harness.settings },
		allowHTTP:              func() bool { return true }, // the fake servers speak plain http; allowPrivate alone drives the SSRF guard
		loadDocument:           harness.load,
		now:                    func() time.Time { return harness.clock },
		jitter:                 func(delay time.Duration) time.Duration { return delay }, // deterministic; jitter has its own test
	}

	return harness
}

// load reads a document through the same transport the client stack uses
func (harness *readerHarness) load(url string) (streams.Document, error) {

	ctx, cancel := context.WithTimeout(context.Background(), harness.loadTimeout)
	defer cancel()

	value := mapof.NewAny()

	err := remote.Get(url).
		Accept("application/activity+json").
		AllowPrivateIPs(harness.allowPrivate).
		WithContext(ctx).
		Result(&value).
		Send()

	if err != nil {
		return streams.NilDocument(), err
	}

	return streams.NewDocument(value), nil
}

// session returns a session whose context carries a post-commit spool, so the tasks Index queues can be read
func (harness *readerHarness) session() (data.Session, *postcommit.Tasks) {

	harness.t.Helper()

	spool := postcommit.NewTasks()
	session, err := harness.server.Session(postcommit.WithContext(context.Background(), spool))
	require.NoError(harness.t, err)

	return session, spool
}

// plainSession returns a session with no spool
func (harness *readerHarness) plainSession() data.Session {

	harness.t.Helper()

	session, err := harness.server.Session(context.Background())
	require.NoError(harness.t, err)

	return session
}

// owner makes a publication, by name
func (harness *readerHarness) owner(name string) primitive.ObjectID {
	harness.owners[name] = harness.fixture.owner(name, nil)
	return harness.owners[name]
}

// saver makes a User who can save Collections, by name
func (harness *readerHarness) saver(name string) primitive.ObjectID {
	harness.savers[name] = harness.fixture.owner(name, nil)
	return harness.savers[name]
}

// feature lists an account on an owner's Recommends list with its consent, and stores its profile
func (harness *readerHarness) feature(ownerName string, actorID string) {
	harness.fixture.member(harness.owners[ownerName], actorID, model.FeatureStateAuthorized, nil)
	harness.fixture.profile(actorID, nil)
}

// save has a saver save an owner's Collection
func (harness *readerHarness) save(saverName string, ownerName string) {
	harness.fixture.save(harness.savers[saverName], harness.owners[ownerName])
}

// publish makes an account on the fake server, with an outbox of the given posts, newest first, in pages
func (harness *readerHarness) publish(fed *fedServer, name string, pageSize int, posts ...readerPostSpec) {

	actor := fed.actorID(name)
	outbox := actor + "/outbox"

	fed.serve("/users/"+name, mapof.Any{"id": actor, "type": "Person", "outbox": outbox})

	pages := (len(posts) + pageSize - 1) / pageSize
	pagePath := func(index int) string { return "/users/" + name + "/outbox?page=" + strconv.Itoa(index+1) }

	if pages == 0 {
		fed.serve("/users/"+name+"/outbox", mapof.Any{"id": outbox, "type": "OrderedCollection", "totalItems": 0})
		return
	}

	fed.serve("/users/"+name+"/outbox", mapof.Any{"id": outbox, "type": "OrderedCollection", "first": fed.URL + pagePath(0)})

	for index := range pages {

		items := make([]any, 0, pageSize)

		for _, spec := range posts[index*pageSize : min((index+1)*pageSize, len(posts))] {
			items = append(items, harness.itemID(fed, name, spec))
			harness.servePost(fed, name, spec)
		}

		page := mapof.Any{"id": fed.URL + pagePath(index), "type": "OrderedCollectionPage", "orderedItems": items}

		if index+1 < pages {
			page["next"] = fed.URL + pagePath(index+1)
		}

		fed.serve(pagePath(index), page)
	}
}

// itemID returns the id the outbox lists for a post
func (harness *readerHarness) itemID(fed *fedServer, name string, spec readerPostSpec) string {

	if spec.itemID != "" {
		return spec.itemID
	}

	return fed.URL + "/users/" + name + "/posts/" + spec.name
}

// servePost makes one post available at its own address, as the client stack would yield it
func (harness *readerHarness) servePost(fed *fedServer, name string, spec readerPostSpec) {

	if spec.itemID != "" {
		return
	}

	author := fed.actorID(name)

	if spec.author != "" {
		author = spec.author
	}

	kind := vocab.ObjectTypeNote
	visibility := "public"

	if spec.kind != "" {
		kind = spec.kind
	}

	if spec.visibility != "" {
		visibility = spec.visibility
	}

	fed.serve("/users/"+name+"/posts/"+spec.name, mapof.Any{
		"id":           fed.URL + "/users/" + name + "/posts/" + spec.name,
		"type":         kind,
		"attributedTo": map[string]any{"id": author, "type": "Person", "name": "Author"},
		"inReplyTo":    spec.replyTo,
		"published":    harness.clock.Add(-spec.age).UTC().Format(time.RFC3339),
		"visibility":   visibility,
		"content":      "A post",
	})
}

// cycle runs Index and returns what it did and the tasks it queued
func (harness *readerHarness) cycle() (CollectionReaderCycle, []queue.Task) {

	harness.t.Helper()

	session, spool := harness.session()

	cycle, err := harness.reader.Index(session)
	require.NoError(harness.t, err)

	return cycle, tasksNamed(spool.Drain(), TaskSavedCollectionMember)
}

// run reads the account a queued task names
func (harness *readerHarness) run(task queue.Task) CollectionMemberRead {

	harness.t.Helper()

	read, err := harness.reader.ReadMember(harness.plainSession(), task.Arguments.GetString("actorId"))
	require.NoError(harness.t, err, "a failed read is recorded on the row, never returned for the queue to retry")

	return read
}

// runAll runs Index, then every task it queued
func (harness *readerHarness) runAll() (CollectionReaderCycle, []CollectionMemberRead) {

	harness.t.Helper()

	cycle, tasks := harness.cycle()
	reads := make([]CollectionMemberRead, 0, len(tasks))

	for _, task := range tasks {
		reads = append(reads, harness.run(task))
	}

	return cycle, reads
}

// row returns the CollectionMember row of an account
func (harness *readerHarness) row(actorID string) model.CollectionMember {

	harness.t.Helper()

	rows := make([]model.CollectionMember, 0)
	require.NoError(harness.t, harness.plainSession().Collection("CollectionMember").Query(&rows, exp.Equal("actorId", actorID)))
	require.Len(harness.t, rows, 1, "one row for %s", actorID)

	return rows[0]
}

// rowCount returns how many CollectionMember rows exist
func (harness *readerHarness) rowCount() int64 {

	harness.t.Helper()

	count, err := harness.plainSession().Collection("CollectionMember").Count(exp.All())
	require.NoError(harness.t, err)

	return count
}

// newsItems returns a User's live NewsItems
func (harness *readerHarness) newsItems(userID primitive.ObjectID) []model.NewsItem {

	harness.t.Helper()

	result := make([]model.NewsItem, 0)
	require.NoError(harness.t, harness.plainSession().Collection("NewsFeed").Query(&result, exp.Equal("userId", userID).AndEqual("deleteDate", 0)))

	return result
}

// newsURLs returns the URLs of a User's NewsItems, sorted
func (harness *readerHarness) newsURLs(userID primitive.ObjectID) []string {

	result := make([]string, 0)

	for _, item := range harness.newsItems(userID) {
		result = append(result, item.URL)
	}

	slices.Sort(result)
	return result
}

// onePost is an outbox of one ordinary public post
func onePost(name string) readerPostSpec {
	return readerPostSpec{name: name, age: time.Hour}
}

/******************************************
 * One read serves everyone
 ******************************************/

// TestCollectionReader_OneReadServesEveryCollectionAndSaver puts one account in three Collections that five
// Users saved, and checks that the account's outbox is read once and every saver gets exactly the posts
// of the Collections they saved
func TestCollectionReader_OneReadServesEveryCollectionAndSaver(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	for _, name := range []string{"one", "two", "three"} {
		harness.owner(name)
		harness.feature(name, alice)
	}

	for _, name := range []string{"s1", "s2", "s3", "s4", "s5"} {
		harness.saver(name)
	}

	harness.save("s1", "one")
	harness.save("s2", "one")
	harness.save("s3", "one")
	harness.save("s3", "two")
	harness.save("s4", "three")
	harness.save("s5", "two")
	harness.save("s5", "three")

	harness.publish(fed, "alice", 10, onePost("a"), onePost("b"), onePost("c"))

	cycle, reads := harness.runAll()

	require.Equal(t, 1, cycle.Members)
	require.Equal(t, 1, cycle.Queued)
	require.Len(t, reads, 1)
	require.Equal(t, 3, reads[0].Kept)
	require.Equal(t, 15, reads[0].Saved, "three posts, five savers")

	require.Equal(t, 1, fed.hitsFor("/users/alice"), "the account is read once")
	require.Equal(t, 1, fed.hitsFor("/users/alice/outbox"), "the outbox is read once")
	require.Equal(t, 1, fed.hitsFor("/users/alice/outbox?page=1"), "its page is read once")

	wantURLs := []string{alice + "/posts/a", alice + "/posts/b", alice + "/posts/c"}

	for name, wantCollections := range map[string][]string{
		"s1": {"one"}, "s2": {"one"}, "s3": {"one", "two"}, "s4": {"three"}, "s5": {"two", "three"},
	} {
		items := harness.newsItems(harness.savers[name])
		require.Equal(t, wantURLs, harness.newsURLs(harness.savers[name]), name)

		want := make([]string, 0)

		for _, owner := range wantCollections {
			want = append(want, harness.owners[owner].Hex())
		}

		for _, item := range items {
			require.Equal(t, model.OriginTypeCollection, item.Origin.Type)
			require.True(t, item.FollowingID.IsZero())
			require.ElementsMatch(t, want, []string(item.CollectionIDs), "%s's items name the Collections they saved", name)
		}
	}

	// A second cycle right away reads nothing: the account is not due, and not claimed twice
	cycle, reads = harness.runAll()
	require.Equal(t, 0, cycle.Queued)
	require.Empty(t, reads)
	require.Equal(t, 1, fed.hitsFor("/users/alice"))
}

/******************************************
 * Caps
 ******************************************/

// seedRows makes the rows of accounts that have waited different lengths of time, oldest first
func (harness *readerHarness) seedRows(actors []string) {

	harness.t.Helper()

	for index, actor := range actors {

		row := model.NewCollectionMember(actor)
		row.NextFetch = harness.clock.Unix() - int64(1000-index)
		row.CreateDate = 1

		_, err := harness.database.Collection("CollectionMember").InsertOne(context.Background(), row)
		require.NoError(harness.t, err)
	}
}

// queuedActors returns the accounts a set of tasks names
func queuedActors(tasks []queue.Task) []string {

	result := make([]string, 0, len(tasks))

	for _, task := range tasks {
		result = append(result, task.Arguments.GetString("actorId"))
	}

	return result
}

// TestCollectionReader_PerHostCapBoundsACycle checks that no server is asked for more accounts than its cap in one
// cycle, however many are due, and that what a cycle leaves is picked up by the next, oldest first
func TestCollectionReader_PerHostCapBoundsACycle(t *testing.T) {

	harness := newReaderHarness(t)
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	hosts := []string{"http://alpha.example", "http://beta.example", "http://gamma.example"}
	actors := make([]string, 0)

	// Nine accounts on three servers; the lower the number, the longer it has waited
	for index := range 9 {
		actor := fmt.Sprintf("%s/users/m%d", hosts[index%3], index)
		actors = append(actors, actor)
		harness.feature("paper", actor)
	}

	harness.seedRows(actors)
	harness.settings.MaxPerHost = 2

	cycle, tasks := harness.cycle()
	require.Equal(t, 9, cycle.Members)
	require.Equal(t, 6, cycle.Due, "the accounts past a server's cap are not even offered")
	require.Equal(t, 6, cycle.Queued)
	require.Zero(t, cycle.Skipped)
	require.ElementsMatch(t, []string{actors[0], actors[1], actors[2], actors[3], actors[4], actors[5]}, queuedActors(tasks), "the two longest-waiting on each server")

	// Nothing is queued twice: the next cycle takes the rest
	cycle, tasks = harness.cycle()
	require.Equal(t, 3, cycle.Due, "the six claimed accounts are not due")
	require.Equal(t, 3, cycle.Queued)
	require.ElementsMatch(t, []string{actors[6], actors[7], actors[8]}, queuedActors(tasks))

	cycle, tasks = harness.cycle()
	require.Zero(t, cycle.Due)
	require.Empty(t, tasks)
}

// TestCollectionReader_DomainCapBoundsACycle checks the cap on one cycle for the whole domain
func TestCollectionReader_DomainCapBoundsACycle(t *testing.T) {

	harness := newReaderHarness(t)
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	actors := make([]string, 0)

	for index := range 9 {
		actor := fmt.Sprintf("http://host%d.example/users/m", index)
		actors = append(actors, actor)
		harness.feature("paper", actor)
	}

	harness.seedRows(actors)
	harness.settings.MaxMembers = 4

	cycle, tasks := harness.cycle()
	require.Equal(t, 4, cycle.Queued)
	require.Equal(t, 4, cycle.Due, "the query stops at the domain's cap")
	require.ElementsMatch(t, actors[:4], queuedActors(tasks), "the four that waited longest")

	_, tasks = harness.cycle()
	require.ElementsMatch(t, actors[4:8], queuedActors(tasks))

	_, tasks = harness.cycle()
	require.ElementsMatch(t, actors[8:], queuedActors(tasks))
}

// TestCollectionReader_ConcurrentIndexesLeaseEachMemberOnce runs eight Index passes at once, as eight servers
// would, and checks that each account is queued exactly once
func TestCollectionReader_ConcurrentIndexesLeaseEachMemberOnce(t *testing.T) {

	harness := newReaderHarness(t)
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	for index := range 12 {
		harness.feature("paper", fmt.Sprintf("http://host%d.example/users/m", index))
	}

	var wait sync.WaitGroup
	var lock sync.Mutex
	queued := make([]string, 0)

	for range 8 {

		wait.Add(1)

		go func() {
			defer wait.Done()

			session, spool := harness.session()
			_, err := harness.reader.Index(session)
			require.NoError(t, err)

			lock.Lock()
			defer lock.Unlock()
			queued = append(queued, queuedActors(tasksNamed(spool.Drain(), TaskSavedCollectionMember))...)
		}()
	}

	wait.Wait()

	require.Len(t, queued, 12, "every account is queued")
	require.Len(t, slices.Compact(slices.Sorted(slices.Values(queued))), 12, "and none twice")
	require.EqualValues(t, 12, harness.rowCount(), "one row each")
}

/******************************************
 * What is read, and what is kept
 ******************************************/

// TestCollectionReader_SecondCycleReadsOnlyWhatIsNew checks the stop point: the second read loads the new post and
// the one it already had, and no further down the outbox
func TestCollectionReader_SecondCycleReadsOnlyWhatIsNew(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)

	harness.publish(fed, "alice", 10,
		readerPostSpec{name: "p3", age: time.Hour},
		readerPostSpec{name: "p2", age: 2 * time.Hour},
		readerPostSpec{name: "p1", age: 3 * time.Hour},
	)

	_, reads := harness.runAll()
	require.Equal(t, 3, reads[0].Saved)

	first := harness.row(alice)
	require.Equal(t, alice+"/posts/p3", first.NewestID)
	require.Equal(t, harness.clock.Add(-time.Hour).Unix(), first.NewestPublished)
	require.Equal(t, harness.clock.Add(collectionReaderCadence).Unix(), first.NextFetch)
	require.Zero(t, first.Failures)
	require.Zero(t, first.LeaseUntil)
	require.Equal(t, harness.clock.Unix(), first.LastFetched)

	// Five hours on: one new post, and the older ones as they are now dated
	harness.clock = harness.clock.Add(5 * time.Hour)

	harness.publish(fed, "alice", 10,
		readerPostSpec{name: "p4", age: time.Hour},
		readerPostSpec{name: "p3", age: 6 * time.Hour},
		readerPostSpec{name: "p2", age: 7 * time.Hour},
		readerPostSpec{name: "p1", age: 8 * time.Hour},
	)

	_, reads = harness.runAll()
	require.Len(t, reads, 1)
	require.False(t, reads[0].Failed, "a clean read")
	require.Equal(t, 1, reads[0].Saved, "only the new post is saved")

	require.Equal(t, 1, fed.hitsFor("/users/alice/posts/p4"))
	require.Equal(t, 2, fed.hitsFor("/users/alice/posts/p3"), "the stop point is loaded to be recognized")
	require.Equal(t, 1, fed.hitsFor("/users/alice/posts/p2"), "nothing below the stop point is loaded again")
	require.Equal(t, 1, fed.hitsFor("/users/alice/posts/p1"))

	require.Len(t, harness.newsItems(harness.savers["reader"]), 4)
	require.Equal(t, alice+"/posts/p4", harness.row(alice).NewestID)
}

// TestCollectionReader_KeepsOnlyPublicOriginalPosts offers every kind of item the rules refuse, among one good post
func TestCollectionReader_KeepsOnlyPublicOriginalPosts(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	elsewhere := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)

	harness.publish(fed, "alice", 20,
		readerPostSpec{name: "future", age: -24 * time.Hour},
		readerPostSpec{name: "good", age: time.Hour},
		readerPostSpec{name: "followers", age: 2 * time.Hour, visibility: "private"},
		readerPostSpec{name: "unlisted", age: 3 * time.Hour, visibility: "unlisted"},
		readerPostSpec{name: "direct", age: 4 * time.Hour, visibility: "direct"},
		readerPostSpec{name: "reply", age: 5 * time.Hour, replyTo: elsewhere.URL + "/notes/1"},
		readerPostSpec{name: "boost", age: 6 * time.Hour, kind: vocab.ActivityTypeAnnounce},
		readerPostSpec{name: "stranger", age: 7 * time.Hour, author: elsewhere.actorID("bob")},
		readerPostSpec{name: "abroad", age: 8 * time.Hour, itemID: elsewhere.URL + "/users/alice/posts/abroad"},
		readerPostSpec{name: "ancient", age: 8 * 24 * time.Hour},
		readerPostSpec{name: "never-reached", age: 9 * 24 * time.Hour},
	)

	_, reads := harness.runAll()

	require.Len(t, reads, 1)
	require.Equal(t, 1, reads[0].Kept)
	require.Equal(t, 1, reads[0].Saved)
	require.Equal(t, []string{alice + "/posts/good"}, harness.newsURLs(harness.savers["reader"]))

	require.Zero(t, elsewhere.total(), "an item on another origin is never fetched")
	require.Zero(t, fed.hitsFor("/users/alice/posts/never-reached"), "the read stops at the first post past the age limit")

	// A post dated ahead does not become the stop point, or it would hide every real post after it
	require.Equal(t, harness.clock.Add(-time.Hour).Unix(), harness.row(alice).NewestPublished)
}

/******************************************
 * Failures
 ******************************************/

// TestCollectionReader_FailuresBackOffAndAreRecorded checks every kind of failed read: counted on the row, the
// wait doubling from thirty minutes to the ceiling, and the task still ending cleanly
func TestCollectionReader_FailuresBackOffAndAreRecorded(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	statuses := map[string]int{"forbidden": 403, "broken": 500, "unavailable": 503, "teapot": 418}
	actors := make([]string, 0)

	for name, code := range statuses {
		fed.status("/users/"+name, code, nil)
		actors = append(actors, fed.actorID(name))
		harness.feature("paper", fed.actorID(name))
	}

	for failures := 1; failures <= 9; failures++ {

		cycle, reads := harness.runAll()
		require.Equal(t, len(statuses), cycle.Queued, "failure %d: every account is due again", failures)

		for _, read := range reads {
			require.True(t, read.Failed)
		}

		for _, actor := range actors {
			row := harness.row(actor)
			require.Equal(t, failures, row.Failures, actor)
			require.Equal(t, harness.clock.Add(backoffDelay(failures)).Unix(), row.NextFetch, "failure %d waits %s", failures, backoffDelay(failures))
			require.Zero(t, row.LeaseUntil)
			require.Equal(t, model.CollectionMemberStatusOK, row.Status)
		}

		// One minute short of the wait, nothing is due
		harness.clock = harness.clock.Add(backoffDelay(failures) - time.Minute)
		cycle, _ = harness.cycle()
		require.Zero(t, cycle.Queued, "failure %d: not due a minute early", failures)

		harness.clock = harness.clock.Add(time.Minute)
	}

	// The same account answering again clears its count and returns to the normal cadence
	harness.publish(fed, "broken", 10)
	_, reads := harness.runAll()
	require.Len(t, reads, len(statuses), "the others are due too, and still failing")

	row := harness.row(fed.actorID("broken"))
	require.Zero(t, row.Failures)
	require.Equal(t, harness.clock.Add(collectionReaderCadence).Unix(), row.NextFetch)
}

// TestCollectionReader_GoneIsNeverReadAgain checks a 410, and a Tombstone (which is how the client stack reports one)
func TestCollectionReader_GoneIsNeverReadAgain(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	fed.status("/users/gone", 410, nil)
	fed.serve("/users/tomb", mapof.Any{"id": fed.actorID("tomb"), "type": "Tombstone"})

	harness.feature("paper", fed.actorID("gone"))
	harness.feature("paper", fed.actorID("tomb"))

	_, reads := harness.runAll()
	require.Len(t, reads, 2)

	for _, name := range []string{"gone", "tomb"} {
		row := harness.row(fed.actorID(name))
		require.Equal(t, model.CollectionMemberStatusGone, row.Status, name)
		require.Zero(t, row.LeaseUntil)
	}

	hits := fed.total()
	harness.clock = harness.clock.Add(30 * 24 * time.Hour)

	// A 410 also takes the account off the lists that carried it, so nothing wants it any more
	cycle, tasks := harness.cycle()
	require.Zero(t, cycle.Members)
	require.Zero(t, cycle.Due)
	require.Empty(t, tasks)
	require.LessOrEqual(t, fed.total()-hits, 2, "a gone account is not read again; the cycle only looks at each profile once")
}

// TestCollectionReader_HonorsRetryAfter checks a 429: the wait is the host's, held between a minute and six hours,
// and it does not count as a failure of the account
func TestCollectionReader_HonorsRetryAfter(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	waits := map[string]struct {
		header string
		want   time.Duration
	}{
		"polite":  {"120", 2 * time.Minute},
		"hasty":   {"1", collectionReaderRetryMin},
		"endless": {"99999999", collectionReaderRetryMax},
	}

	for name, wait := range waits {
		fed.status("/users/"+name, 429, map[string]string{"Retry-After": wait.header})
		harness.feature("paper", fed.actorID(name))
	}

	_, reads := harness.runAll()
	require.Len(t, reads, 3)

	for name, wait := range waits {
		row := harness.row(fed.actorID(name))
		require.Zero(t, row.Failures, "%s: a throttle is not the account's failure", name)
		require.Equal(t, harness.clock.Add(wait.want).Unix(), row.NextFetch, name)
		require.Zero(t, row.LeaseUntil, name)
	}

	for _, read := range reads {
		require.True(t, read.Failed)
		require.Positive(t, read.Delay)
	}

	// Nothing is asked again before the wait
	harness.clock = harness.clock.Add(30 * time.Second)
	cycle, _ := harness.cycle()
	require.Zero(t, cycle.Queued)
}

// TestCollectionReader_ATimeoutIsAFailure holds a request open past the client's limit
func TestCollectionReader_ATimeoutIsAFailure(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", fed.actorID("slow"))

	fed.handle("/users/slow", func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-fed.done:
		case <-r.Context().Done():
		case <-time.After(10 * time.Second):
		}
	})

	harness.loadTimeout = 200 * time.Millisecond

	started := time.Now()
	_, reads := harness.runAll()

	require.Less(t, time.Since(started), 5*time.Second)
	require.Len(t, reads, 1)
	require.True(t, reads[0].Failed)

	row := harness.row(fed.actorID("slow"))
	require.Equal(t, 1, row.Failures)
	require.Equal(t, harness.clock.Add(backoffDelay(1)).Unix(), row.NextFetch)
}

// TestCollectionReader_AnOutboxCannotMakeTheReadUnbounded checks the bounds on what a hostile outbox can cost
func TestCollectionReader_AnOutboxCannotMakeTheReadUnbounded(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	elsewhere := newFedServer(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	pageOf := func(name string, page int, items []any, next string) {
		value := mapof.Any{"id": fmt.Sprintf("%s/users/%s/outbox?page=%d", fed.URL, name, page), "type": "OrderedCollectionPage", "orderedItems": items}

		if next != "" {
			value["next"] = next
		}

		fed.serve(fmt.Sprintf("/users/%s/outbox?page=%d", name, page), value)
	}

	account := func(name string, outbox string) {
		fed.serve("/users/"+name, mapof.Any{"id": fed.actorID(name), "type": "Person", "outbox": outbox})
		harness.feature("paper", fed.actorID(name))
	}

	post := func(name string, post string) string {
		harness.servePost(fed, name, readerPostSpec{name: post, age: time.Hour})
		return fmt.Sprintf("%s/users/%s/posts/%s", fed.URL, name, post)
	}

	// A page whose next link is itself
	account("selfish", fed.URL+"/users/selfish/outbox?page=1")
	pageOf("selfish", 1, []any{post("selfish", "a")}, fed.URL+"/users/selfish/outbox?page=1")

	// A chain of pages that never ends
	account("endless", fed.URL+"/users/endless/outbox?page=1")

	for page := 1; page <= 50; page++ {
		pageOf("endless", page, []any{post("endless", fmt.Sprintf("e%d", page))}, fmt.Sprintf("%s/users/endless/outbox?page=%d", fed.URL, page+1))
	}

	// One page with five hundred items
	account("huge", fed.URL+"/users/huge/outbox?page=1")
	items := make([]any, 0, 500)

	for index := range 500 {
		items = append(items, post("huge", fmt.Sprintf("h%d", index)))
	}

	pageOf("huge", 1, items, "")

	// A page that sends the reader to another server for the next
	account("wanderer", fed.URL+"/users/wanderer/outbox?page=1")
	pageOf("wanderer", 1, []any{post("wanderer", "w")}, elsewhere.URL+"/users/wanderer/outbox?page=2")

	// An outbox that is itself on another server
	account("lost", elsewhere.URL+"/users/lost/outbox")

	harness.settings.MaxPages = 3
	harness.settings.MaxItems = 20

	_, reads := harness.runAll()
	require.Len(t, reads, 5)

	require.Equal(t, 1, fed.hitsFor("/users/selfish/outbox?page=1"), "a page that links to itself is read once")

	for page := 1; page <= 3; page++ {
		require.Equal(t, 1, fed.hitsFor(fmt.Sprintf("/users/endless/outbox?page=%d", page)), "page %d", page)
	}

	require.Zero(t, fed.hitsFor("/users/endless/outbox?page=4"), "the page cap holds")

	loaded := 0

	for index := range 500 {
		loaded += fed.hitsFor(fmt.Sprintf("/users/huge/posts/h%d", index))
	}

	require.Equal(t, 20, loaded, "the item cap holds")

	require.Zero(t, elsewhere.total(), "no link is followed to another origin")
	require.Equal(t, []string{fed.actorID("wanderer") + "/posts/w"}, harness.newsURLs(harness.savers["reader"])[len(harness.newsURLs(harness.savers["reader"]))-1:], "what came before the bad link was kept")
	require.Equal(t, 1, harness.row(fed.actorID("lost")).Failures, "an outbox on another server is a failure")
}

// TestCollectionReader_PrivateAddressesAreRefusedUnlessAllowed checks the guard against reading an account at a
// private address, and that it is the domain's allowance that lifts it
func TestCollectionReader_PrivateAddressesAreRefusedUnlessAllowed(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	harness.allowPrivate = false
	_, reads := harness.runAll()

	require.Len(t, reads, 1)
	require.True(t, reads[0].Failed)
	require.Zero(t, fed.total(), "the private address was never reached")
	require.Equal(t, 1, harness.row(alice).Failures)
	require.Empty(t, harness.newsItems(harness.savers["reader"]))

	harness.allowPrivate = true
	harness.clock = harness.clock.Add(time.Hour)

	_, reads = harness.runAll()
	require.Len(t, reads, 1)
	require.False(t, reads[0].Failed)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
}

/******************************************
 * Consent, the switch, and leases
 ******************************************/

// TestCollectionReader_WithdrawnConsentReadsNothing checks that consent is read again each cycle, and again by
// the task itself, which may run long after Index queued it
func TestCollectionReader_WithdrawnConsentReadsNothing(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	_, reads := harness.runAll()
	require.Len(t, reads, 1)

	hits := fed.total()
	harness.clock = harness.clock.Add(5 * time.Hour)

	// Index queues the account, and then the account refuses before the task runs
	cycle, tasks := harness.cycle()
	require.Equal(t, 1, cycle.Queued)
	require.Len(t, tasks, 1)

	_, err := harness.database.Collection("Recommendation").UpdateOne(context.Background(),
		map[string]any{"actorId": alice}, map[string]any{"$set": map[string]any{"featureState": model.FeatureStateRefused}})
	require.NoError(t, err)

	read := harness.run(tasks[0])
	require.True(t, read.Skipped)
	require.Equal(t, hits, fed.total(), "a refusing account is not read")
	require.Zero(t, harness.rowCount(), "its bookkeeping goes with it")

	// And the next cycle no longer wants it
	harness.clock = harness.clock.Add(5 * time.Hour)
	cycle, tasks = harness.cycle()
	require.Zero(t, cycle.Members)
	require.Empty(t, tasks)
	require.Equal(t, hits, fed.total())
}

// TestCollectionReader_SwitchOffDoesNothing checks that a domain that has not turned the reader on sends nothing and
// writes nothing, even with Collections saved and members waiting
func TestCollectionReader_SwitchOffDoesNothing(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	harness.settings.Enabled = false

	cycle, tasks := harness.cycle()
	require.Equal(t, CollectionReaderCycle{}, cycle)
	require.Empty(t, tasks)
	require.Zero(t, harness.rowCount(), "no row is made")

	read, err := harness.reader.ReadMember(harness.plainSession(), alice)
	require.NoError(t, err)
	require.True(t, read.Skipped)

	require.Zero(t, fed.total(), "nothing was asked of any server")
	require.Zero(t, harness.rowCount())
	require.Empty(t, harness.newsItems(harness.savers["reader"]))
	require.False(t, harness.reader.Enabled())

	// Switched on, the same data is read
	harness.settings.Enabled = true
	require.True(t, harness.reader.Enabled())

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
}

// TestCollectionReader_ARepeatedTaskReadsNothing checks that a task delivered twice reads once, and that a
// task for an account that is not due (read since, or backing off) does nothing
func TestCollectionReader_ARepeatedTaskReadsNothing(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	_, tasks := harness.cycle()
	require.Len(t, tasks, 1)
	require.Positive(t, harness.row(alice).LeaseUntil, "Index leased the row to queue the task")

	// A malformed id is refused before anything is loaded
	read, err := harness.reader.ReadMember(harness.plainSession(), "file:///etc/passwd")
	require.NoError(t, err)
	require.True(t, read.Skipped)
	require.Zero(t, fed.total())

	read = harness.run(tasks[0])
	require.False(t, read.Skipped)
	require.Equal(t, 1, read.Saved)
	require.Zero(t, harness.row(alice).LeaseUntil, "the lease is let go")

	// The same task again finds the account read and not due
	read = harness.run(tasks[0])
	require.True(t, read.Skipped)
	require.Equal(t, 1, fed.hitsFor("/users/alice"))
}

// TestCollectionReader_ATaskThatWaitedPastItsLeaseStillRuns checks the lease handoff when the queue is slower than
// the lease: Index leases the account again and queues a second task, the queue drops it because one is already
// stored, and the first task, which carries nothing but the account, must still read
func TestCollectionReader_ATaskThatWaitedPastItsLeaseStillRuns(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	_, first := harness.cycle()
	require.Len(t, first, 1)
	firstLease := harness.row(alice).LeaseUntil

	// The task waits past its lease, and a later Index leases the account again
	harness.clock = harness.clock.Add(collectionReaderLease + time.Minute)
	_, second := harness.cycle()
	require.Len(t, second, 1, "the account was due again")
	require.Greater(t, harness.row(alice).LeaseUntil, firstLease)

	// The queue keeps the first task and drops the second, so only the first runs
	read := harness.run(first[0])
	require.False(t, read.Skipped, "the waiting task reads")
	require.Equal(t, 1, read.Saved)
	require.Zero(t, harness.row(alice).LeaseUntil)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)

	// Were the dropped task delivered after all, it would find the account read
	require.True(t, harness.run(second[0]).Skipped)
	require.Equal(t, 1, fed.hitsFor("/users/alice"))
}

// TestCollectionReader_AnUnsaveDuringTheReadLeavesNothingBehind checks that a User who unsaves after the read has
// worked out who it serves, but before it saves, does not keep the posts it then writes
func TestCollectionReader_AnUnsaveDuringTheReadLeavesNothingBehind(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.owner("other")
	harness.saver("leaver")
	harness.saver("stayer")
	harness.saver("partial")
	harness.feature("paper", alice)
	harness.feature("other", alice)
	harness.save("leaver", "paper")
	harness.save("stayer", "paper")
	harness.save("partial", "paper")
	harness.save("partial", "other")
	harness.publish(fed, "alice", 10, onePost("a"))

	harness.reader.afterAudiences = func() {
		saved := harness.reader.savedCollectionService
		require.NoError(t, saved.Unsave(harness.plainSession(), harness.savers["leaver"], harness.owners["paper"].Hex()))
		require.NoError(t, saved.Unsave(harness.plainSession(), harness.savers["partial"], harness.owners["paper"].Hex()))
	}

	_, reads := harness.runAll()
	require.Len(t, reads, 1)

	require.Empty(t, harness.newsItems(harness.savers["leaver"]), "nothing is left for a User who no longer saves it")
	require.Len(t, harness.newsItems(harness.savers["stayer"]), 1)

	items := harness.newsItems(harness.savers["partial"])
	require.Len(t, items, 1, "the Collection they still save keeps the post")
	require.Equal(t, []string{harness.owners["other"].Hex()}, []string(items[0].CollectionIDs))
}

// TestCollectionReader_ANewSaverGetsTheBacklogAfterARewind runs the reader end to end: one User saves and is served,
// a second saves later, and the next scheduled read gives the second User the posts the first already has, without
// duplicating or disturbing the first User's items
func TestCollectionReader_ANewSaverGetsTheBacklogAfterARewind(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("early")
	harness.saver("late")
	harness.save("early", "paper")
	harness.feature("paper", alice)

	harness.publish(fed, "alice", 10,
		readerPostSpec{name: "p2", age: time.Hour},
		readerPostSpec{name: "p1", age: 2 * time.Hour},
	)

	_, reads := harness.runAll()
	require.Equal(t, 2, reads[0].Saved)
	require.NotZero(t, harness.row(alice).NewestPublished, "the stop point is set")

	before := harness.newsItems(harness.savers["early"])
	require.Len(t, before, 2)

	// The late saver saves through the service, so the rewind is the real one
	_, created, err := harness.reader.savedCollectionService.Save(harness.plainSession(), harness.savers["late"], harness.owners["paper"].Hex())
	require.NoError(t, err)
	require.True(t, created)
	require.Zero(t, harness.row(alice).NewestPublished, "the save cleared the stop point")
	require.Empty(t, harness.newsItems(harness.savers["late"]), "nothing arrives until the next read")

	// The next scheduled read, with nothing new posted
	harness.clock = harness.clock.Add(collectionReaderCadence + time.Minute)
	_, reads = harness.runAll()
	require.Len(t, reads, 1)
	require.False(t, reads[0].Failed)

	require.Equal(t, []string{alice + "/posts/p1", alice + "/posts/p2"}, harness.newsURLs(harness.savers["late"]), "the new saver has the backlog")

	after := harness.newsItems(harness.savers["early"])
	require.Len(t, after, 2, "the first saver gets no copies")

	for index := range before {
		require.Equal(t, before[index].NewsItemID, after[index].NewsItemID)
		require.Equal(t, before[index].URL, after[index].URL)
	}

	// And the stop point is back, so the read after that is the short one again
	require.NotZero(t, harness.row(alice).NewestPublished)
}

// TestCollectionReader_ASaveDuringTheReadIsNotUndone checks the race the rewind guards: a read that is already
// running when a User saves must not write its older stop point over the rewind, or the new saver would miss
// the backlog until the account posted again
func TestCollectionReader_ASaveDuringTheReadIsNotUndone(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("early")
	harness.saver("late")
	harness.save("early", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	// The read has worked out who it serves and is about to save, and the late User saves now
	harness.reader.afterAudiences = func() {
		_, created, err := harness.reader.savedCollectionService.Save(harness.plainSession(), harness.savers["late"], harness.owners["paper"].Hex())
		require.NoError(t, err)
		require.True(t, created)
	}

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.Len(t, harness.newsItems(harness.savers["early"]), 1)
	require.Empty(t, harness.newsItems(harness.savers["late"]), "this read did not know about the new saver")

	row := harness.row(alice)
	require.Zero(t, row.NewestPublished, "the read did not put its stop point back over the rewind")
	require.Zero(t, row.LeaseUntil, "the lease is let go and the rest of the outcome is recorded")
	require.Equal(t, harness.clock.Add(collectionReaderCadence).Unix(), row.NextFetch)

	harness.reader.afterAudiences = nil

	// The next read gives the late saver the post
	harness.clock = harness.clock.Add(collectionReaderCadence + time.Minute)
	_, reads = harness.runAll()
	require.Len(t, reads, 1)
	require.Len(t, harness.newsItems(harness.savers["late"]), 1)
	require.Len(t, harness.newsItems(harness.savers["early"]), 1)
}

// TestCollectionReader_ABlockedSaverIsNotServed checks that a Collection's owner blocking a User keeps that User's
// feed from being filled by the owner's publication, as the Collection API refuses them
func TestCollectionReader_ABlockedSaverIsNotServed(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.owner("other")
	harness.saver("welcome")
	harness.saver("blocked")
	harness.saver("both")
	harness.feature("paper", alice)
	harness.feature("other", alice)

	harness.save("welcome", "paper")
	harness.save("blocked", "paper")
	harness.save("both", "paper")
	harness.save("both", "other")

	for _, saver := range []string{"blocked", "both"} {
		profileURL := "https://local.example/@" + saver

		_, err := harness.database.Collection("Rule").InsertOne(context.Background(), map[string]any{
			"_id": primitive.NewObjectID(), "userId": harness.owners["paper"], "type": model.RuleTypeActor, "action": model.RuleActionBlock,
			"trigger": profileURL, "matchKey": model.RuleMatchKey(model.RuleTypeActor, profileURL), "expireDate": 0, "deleteDate": 0,
		})
		require.NoError(t, err)
	}

	harness.publish(fed, "alice", 10, onePost("a"))
	_, reads := harness.runAll()
	require.Len(t, reads, 1)

	require.Len(t, harness.newsItems(harness.savers["welcome"]), 1)
	require.Empty(t, harness.newsItems(harness.savers["blocked"]), "blocked by the only Collection they saved")

	items := harness.newsItems(harness.savers["both"])
	require.Len(t, items, 1, "blocked by one of two Collections, they still get the other's")
	require.Equal(t, []string{harness.owners["other"].Hex()}, []string(items[0].CollectionIDs))
}
