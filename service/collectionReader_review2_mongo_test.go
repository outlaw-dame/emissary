package service

import (
	"context"
	"encoding/binary"
	"fmt"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

/******************************************
 * The stop point
 ******************************************/

// TestCollectionReader_StopPointHoldsAtAnItemThatMayLoadNextTime has an item in the middle of the outbox fail
// with a 500, and checks that the stop point stays below it, so the next read tries it again, while an item the
// server has settled (a 404) does not hold anything back
func TestCollectionReader_StopPointHoldsAtAnItemThatMayLoadNextTime(t *testing.T) {

	setup := func(t *testing.T, code int) (*readerHarness, *fedServer, string) {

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

		fed.status("/users/alice/posts/p2", code, nil)

		return harness, fed, alice
	}

	t.Run("500", func(t *testing.T) {

		harness, fed, alice := setup(t, 500)

		_, reads := harness.runAll()
		require.Equal(t, 2, reads[0].Saved, "the two that loaded")
		require.Equal(t, alice+"/posts/p1", harness.row(alice).NewestID, "the stop point is below the item that failed")

		// The server recovers, and the next read picks the item up
		harness.servePost(fed, "alice", readerPostSpec{name: "p2", age: 2 * time.Hour})
		harness.clock = harness.clock.Add(5 * time.Hour)

		_, reads = harness.runAll()
		require.Equal(t, 1, reads[0].Saved, "only the item that was missed is new")
		require.Len(t, harness.newsItems(harness.savers["reader"]), 3)
		require.Equal(t, alice+"/posts/p3", harness.row(alice).NewestID, "and then the stop point moves up")
	})

	t.Run("404", func(t *testing.T) {

		harness, _, alice := setup(t, 404)

		_, reads := harness.runAll()
		require.Equal(t, 2, reads[0].Saved)
		require.Equal(t, alice+"/posts/p3", harness.row(alice).NewestID, "a deleted item is not worth another try")
	})

	t.Run("nothing after it", func(t *testing.T) {

		harness := newReaderHarness(t)
		fed := newFedServer(t)
		alice := fed.actorID("alice")

		harness.owner("paper")
		harness.saver("reader")
		harness.save("reader", "paper")
		harness.feature("paper", alice)
		harness.publish(fed, "alice", 10, readerPostSpec{name: "p2", age: time.Hour}, readerPostSpec{name: "p1", age: 2 * time.Hour})
		fed.status("/users/alice/posts/p1", 503, nil)

		_, reads := harness.runAll()
		require.Equal(t, 1, reads[0].Saved)
		require.Empty(t, harness.row(alice).NewestID, "no item below the failure was seen, so no stop point is set")
	})
}

// TestCollectionReader_StopPointHoldsAtAPageThatMayLoadNextTime has the second page fail, with a 500 and with a 404
func TestCollectionReader_StopPointHoldsAtAPageThatMayLoadNextTime(t *testing.T) {

	for code, wantStop := range map[int]bool{500: false, 404: true} {

		t.Run(fmt.Sprint(code), func(t *testing.T) {

			harness := newReaderHarness(t)
			fed := newFedServer(t)
			alice := fed.actorID("alice")

			harness.owner("paper")
			harness.saver("reader")
			harness.save("reader", "paper")
			harness.feature("paper", alice)
			harness.publish(fed, "alice", 1, readerPostSpec{name: "p2", age: time.Hour}, readerPostSpec{name: "p1", age: 2 * time.Hour})
			fed.status("/users/alice/outbox?page=2", code, nil)

			_, reads := harness.runAll()
			require.Equal(t, 1, reads[0].Saved)

			if wantStop {
				require.Equal(t, alice+"/posts/p2", harness.row(alice).NewestID)
			} else {
				require.Empty(t, harness.row(alice).NewestID, "what is on that page is not known, so nothing is set above it")
			}
		})
	}
}

// TestCollectionReader_APostOlderThanTheStopPointEndsTheRead has a stop point whose item is no longer in the
// outbox, and checks that the read stops at the first post older than it and does not save it
func TestCollectionReader_APostOlderThanTheStopPointEndsTheRead(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)

	harness.publish(fed, "alice", 10, readerPostSpec{name: "p3", age: time.Hour})
	harness.runAll()

	// The item the stop point names has gone from the outbox
	_, err := harness.database.Collection("CollectionMember").UpdateOne(context.Background(), bson.M{"actorId": alice}, bson.M{"$set": bson.M{"newestId": "https://nowhere.example/gone"}})
	require.NoError(t, err)

	harness.clock = harness.clock.Add(5 * time.Hour)
	harness.publish(fed, "alice", 10,
		readerPostSpec{name: "new", age: time.Hour},
		readerPostSpec{name: "old", age: 8 * time.Hour},
		readerPostSpec{name: "older", age: 9 * time.Hour},
	)

	_, reads := harness.runAll()
	require.Equal(t, 1, reads[0].Saved)
	require.Equal(t, []string{alice + "/posts/new", alice + "/posts/p3"}, harness.newsURLs(harness.savers["reader"]))
	require.Zero(t, fed.hitsFor("/users/alice/posts/older"), "the read ended at the first older post")
}

// TestCollectionReader_ATooManyRequestsItemEndsTheRead has one item answer 429 and checks that nothing below it is
// asked for, nothing is saved, and the account waits as long as the host said
func TestCollectionReader_ATooManyRequestsItemEndsTheRead(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("p1"), onePost("p2"), onePost("p3"), onePost("p4"))
	fed.status("/users/alice/posts/p2", 429, map[string]string{"Retry-After": "600"})

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.True(t, reads[0].Failed)
	require.Equal(t, 10*time.Minute, reads[0].Delay)
	require.Zero(t, fed.hitsFor("/users/alice/posts/p3"), "the throttled host is not asked for more")
	require.Zero(t, fed.hitsFor("/users/alice/posts/p4"))
	require.Empty(t, harness.newsItems(harness.savers["reader"]))

	row := harness.row(alice)
	require.Zero(t, row.Failures, "a 429 is not the account's failure")
	require.Equal(t, harness.clock.Add(10*time.Minute).Unix(), row.NextFetch)
}

// TestCollectionReader_ACreateForAnotherOriginIsNotFetched has an outbox item that is a Create whose object lives
// on another server, and checks that the other server is never asked
func TestCollectionReader_ACreateForAnotherOriginIsNotFetched(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	elsewhere := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)

	create := alice + "/posts/c1"
	harness.publish(fed, "alice", 10, readerPostSpec{name: "c1", age: time.Hour, itemID: create})
	fed.serve("/users/alice/posts/c1", mapof.Any{"id": create, "type": "Create", "actor": alice, "object": elsewhere.URL + "/posts/x"})
	elsewhere.serve("/posts/x", mapof.Any{"id": elsewhere.URL + "/posts/x", "type": "Note", "content": "Hello"})

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.False(t, reads[0].Failed)
	require.Zero(t, elsewhere.total(), "no request goes to the other server")
	require.Empty(t, harness.newsItems(harness.savers["reader"]))
}

// TestCollectionReader_ACreateWithABareObjectURLIsDropped pins that the object's own addressing decides.  When a
// Create names its object by URL (Emissary's outbox does), the object is loaded alone, and the Create's `to` is
// not carried over to it.  An object that names no audience of its own is dropped; the same post embedded with
// its audience is kept.  Nothing is stored and nothing is fetched for the dropped one beyond the object itself.
// asnormalizer's TestClient_CreateWithBareObjectKeepsAudience covers a bare object that does name its audience.
func TestCollectionReader_ACreateWithABareObjectURLIsDropped(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)

	published := harness.clock.Add(-time.Hour).UTC().Format(time.RFC3339)
	post := func(name string) mapof.Any {
		return mapof.Any{
			"id": alice + "/posts/" + name, "type": "Note", "attributedTo": map[string]any{"id": alice, "type": "Person"},
			"published": published, "content": "A post",
		}
	}

	bare := alice + "/posts/bare"
	embedded := alice + "/posts/embedded"
	harness.publish(fed, "alice", 10,
		readerPostSpec{name: "bare", age: time.Hour, itemID: bare},
		readerPostSpec{name: "embedded", age: time.Hour, itemID: embedded},
	)

	// The object of the first is only a URL, and the document at that URL says nothing of its audience
	fed.serve("/users/alice/posts/bare", mapof.Any{"id": bare, "type": "Create", "actor": alice, "to": []string{"https://www.w3.org/ns/activitystreams#Public"}, "object": bare + "-note"})
	fed.serve("/users/alice/posts/bare-note", post("bare-note"))

	// The second carries its object, with the audience word the client stack would give it
	object := post("embedded")
	object["visibility"] = "public"
	fed.serve("/users/alice/posts/embedded", mapof.Any{"id": embedded, "type": "Create", "actor": alice, "to": []string{"https://www.w3.org/ns/activitystreams#Public"}, "object": object})

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.False(t, reads[0].Failed)

	require.Equal(t, []string{alice + "/posts/embedded"}, harness.newsURLs(harness.savers["reader"]), "only the embedded post is kept")
	require.Equal(t, 1, fed.hitsFor("/users/alice/posts/bare-note"), "the bare object was looked at, once, and refused")
}

/******************************************
 * Stored posts that went away
 ******************************************/

// storePosts has the saver read an account's posts, and returns the harness clock moved past the recheck interval
func storePosts(t *testing.T, harness *readerHarness, fed *fedServer, names ...string) {

	t.Helper()

	specs := make([]readerPostSpec, 0, len(names))

	for _, name := range names {
		specs = append(specs, onePost(name))
	}

	harness.publish(fed, "alice", max(len(names), 1), specs...)

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.GreaterOrEqual(t, reads[0].Saved, len(names))
	require.Len(t, harness.newsItems(harness.savers["reader"]), len(names))

	harness.clock = harness.clock.Add(collectionReaderRecheckEvery + time.Hour)
}

// recheckHarness is a reader with one saver of one account's posts
func recheckHarness(t *testing.T) (*readerHarness, *fedServer) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)

	harness.settings.MaxItems = 40
	harness.settings.MaxSaved = 40
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", fed.actorID("alice"))

	return harness, fed
}

// TestCollectionReader_StoredPostsThatWentAwayAreTakenOff has an account delete one post, replace another with a
// Tombstone, make a third followers-only, and refuse the server a fourth, and checks that only the first three
// go, once each, and that the others are not looked at again until their next turn
func TestCollectionReader_StoredPostsThatWentAwayAreTakenOff(t *testing.T) {

	harness, fed := recheckHarness(t)
	harness.saver("second")
	harness.save("second", "paper")

	storePosts(t, harness, fed, "deleted", "tombstone", "private", "refused", "fine")

	alice := fed.actorID("alice")
	postPath := func(name string) string { return "/users/alice/posts/" + name }

	fed.status(postPath("deleted"), 404, nil)
	fed.serve(postPath("tombstone"), mapof.Any{"id": alice + "/posts/tombstone", "type": "Tombstone"})
	harness.servePost(fed, "alice", readerPostSpec{name: "private", age: time.Hour, visibility: "followers"})
	fed.status(postPath("refused"), 403, nil)

	cycle, _ := harness.cycle()
	require.Equal(t, 5, cycle.Rechecked)
	require.Equal(t, 6, cycle.Withdrawn, "three posts, for each of two savers")

	for _, saver := range []string{"reader", "second"} {

		require.Equal(t, []string{alice + "/posts/fine", alice + "/posts/refused"}, harness.newsURLs(harness.savers[saver]), "a refusal is not a deletion")

		for _, item := range harness.newsItems(harness.savers[saver]) {
			require.Equal(t, harness.clock.Unix(), item.CollectionCheckDate, "every post had its turn")
		}
	}

	hits := fed.total()
	cycle, _ = harness.cycle()
	require.Zero(t, cycle.Rechecked, "nothing is looked at twice inside the interval")
	require.Equal(t, hits, fed.total())

	// Past the interval, the two that are left are looked at again
	harness.clock = harness.clock.Add(collectionReaderRecheckEvery + time.Minute)
	cycle, _ = harness.cycle()
	require.Equal(t, 2, cycle.Rechecked)
	require.Zero(t, cycle.Withdrawn)
}

// TestCollectionReader_RecheckLooksAtAFewPostsPerCycle checks the per-cycle bound, that every post gets its turn
// over several cycles, and that nothing is asked for in a cycle that has nothing due
func TestCollectionReader_RecheckLooksAtAFewPostsPerCycle(t *testing.T) {

	harness, fed := recheckHarness(t)
	harness.settings.MaxPerHost = collectionReaderRecheckMax + 20
	harness.settings.MaxItems = collectionReaderRecheckMax + 20
	harness.settings.MaxSaved = collectionReaderRecheckMax + 20
	names := make([]string, 0, collectionReaderRecheckMax+5)

	for index := range collectionReaderRecheckMax + 5 {
		names = append(names, fmt.Sprintf("p%02d", index))
	}

	storePosts(t, harness, fed, names...)

	cycle, _ := harness.cycle()
	require.Equal(t, collectionReaderRecheckMax, cycle.Rechecked)

	cycle, _ = harness.cycle()
	require.Equal(t, 5, cycle.Rechecked, "the ones not yet looked at come next")

	cycle, _ = harness.cycle()
	require.Zero(t, cycle.Rechecked)
}

// TestCollectionReader_RecheckStopsWhenAHostFails has every post fail with a 500, and checks that the cycle gives
// up after a few instead of asking for all of them, and that nothing is taken off
func TestCollectionReader_RecheckStopsWhenAHostFails(t *testing.T) {

	harness, fed := recheckHarness(t)
	names := make([]string, 0, 10)

	for index := range 10 {
		names = append(names, fmt.Sprintf("p%02d", index))
	}

	storePosts(t, harness, fed, names...)

	for _, name := range names {
		fed.status("/users/alice/posts/"+name, 500, nil)
	}

	cycle, _ := harness.cycle()
	require.Equal(t, collectionReaderRecheckFailures, cycle.Rechecked)
	require.Zero(t, cycle.Withdrawn)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 10)

	// The ones that failed went to the back of the line, so the next cycle asks about others
	cycle, _ = harness.cycle()
	require.Equal(t, collectionReaderRecheckFailures, cycle.Rechecked)
}

// TestCollectionReader_RecheckStopsOnTooManyRequests has the host throttle the first check, and checks that no
// other post on it is asked for in that cycle, and that the throttled post waits its turn like any other
func TestCollectionReader_RecheckStopsOnTooManyRequests(t *testing.T) {

	harness, fed := recheckHarness(t)
	storePosts(t, harness, fed, "a", "b", "c")

	for _, name := range []string{"a", "b", "c"} {
		fed.status("/users/alice/posts/"+name, 429, map[string]string{"Retry-After": "60"})
	}

	hits := fed.total()
	cycle, _ := harness.cycle()
	require.Equal(t, 1, cycle.Rechecked)
	require.Zero(t, cycle.Withdrawn)
	require.Equal(t, hits+1, fed.total(), "one request, and then the host was left alone")
	require.Len(t, harness.newsItems(harness.savers["reader"]), 3)

	stamped := 0

	for _, item := range harness.newsItems(harness.savers["reader"]) {
		if item.CollectionCheckDate == harness.clock.Unix() {
			stamped++
		}
	}

	require.Equal(t, 1, stamped, "the throttled post had its turn")
}

// setCheckDates puts the posts at the given places in the recheck line (lower goes first)
func setCheckDates(t *testing.T, harness *readerHarness, fed *fedServer, dates map[string]int64) {

	t.Helper()

	for name, date := range dates {
		_, err := harness.database.Collection("NewsFeed").UpdateMany(context.Background(), bson.M{"url": fed.actorID("alice") + "/posts/" + name}, bson.M{"$set": bson.M{"collectionCheckDate": date}})
		require.NoError(t, err)
	}
}

// TestCollectionReader_AThrottledPostDoesNotBlockTheLine has three posts that answer 429 at the head of the line
// and three deleted posts behind them, and checks that the deleted ones are found within a few cycles: the
// throttled posts take their turn at the back instead of being asked for first every time
func TestCollectionReader_AThrottledPostDoesNotBlockTheLine(t *testing.T) {

	harness, fed := recheckHarness(t)
	storePosts(t, harness, fed, "a", "b", "c", "d", "e", "f")

	for _, name := range []string{"d", "e", "f"} {
		fed.status("/users/alice/posts/"+name, 429, map[string]string{"Retry-After": "60"})
	}

	for _, name := range []string{"a", "b", "c"} {
		fed.status("/users/alice/posts/"+name, 404, nil)
	}

	setCheckDates(t, harness, fed, map[string]int64{"d": 1, "e": 2, "f": 3, "a": 4, "b": 5, "c": 6})

	for range 4 {
		harness.clock = harness.clock.Add(collectionReaderRecheckEvery + time.Hour)
		harness.cycle()
	}

	require.Equal(t, []string{
		fed.actorID("alice") + "/posts/d",
		fed.actorID("alice") + "/posts/e",
		fed.actorID("alice") + "/posts/f",
	}, harness.newsURLs(harness.savers["reader"]), "the deleted posts were found behind the throttled ones")
}

// TestCollectionReader_ARetryAfterKeepsAPostAwayLonger checks that a post whose host asked for a long wait is not
// asked for again until then, and that a wait longer than a day is held to a day
func TestCollectionReader_ARetryAfterKeepsAPostAwayLonger(t *testing.T) {

	harness, fed := recheckHarness(t)
	storePosts(t, harness, fed, "a")
	fed.status("/users/alice/posts/a", 429, map[string]string{"Retry-After": "604800"})

	cycle, _ := harness.cycle()
	require.Equal(t, 1, cycle.Rechecked)

	item := harness.newsItems(harness.savers["reader"])[0]
	require.Equal(t, harness.clock.Add(collectionBackoffForRecheck()).Unix(), item.CollectionCheckDate, "held to a day, counted from the check")

	harness.clock = harness.clock.Add(collectionReaderBackoffMax - time.Hour)
	cycle, _ = harness.cycle()
	require.Zero(t, cycle.Rechecked, "still waiting")

	harness.clock = harness.clock.Add(collectionReaderRecheckEvery + 2*time.Hour)
	cycle, _ = harness.cycle()
	require.Equal(t, 1, cycle.Rechecked, "its wait is over")
}

// collectionBackoffForRecheck is how far past the check a throttled post's date is put: the longest wait, less the
// interval every post waits anyway
func collectionBackoffForRecheck() time.Duration {
	return collectionReaderBackoffMax - collectionReaderRecheckEvery
}

// TestCollectionReader_RecheckSpreadsAcrossHosts checks that one cycle asks one host about at most MaxPerHost
// posts, that the rest of its posts are looked at in the cycles after, and that another host's posts are not held back
func TestCollectionReader_RecheckSpreadsAcrossHosts(t *testing.T) {

	harness, fed := recheckHarness(t)
	harness.settings.MaxPerHost = 3
	other := newFedServer(t)

	harness.feature("paper", other.actorID("bob"))
	harness.publish(fed, "alice", 10, onePost("a"), onePost("b"), onePost("c"), onePost("d"), onePost("e"), onePost("f"), onePost("g"))
	harness.publish(other, "bob", 10, onePost("x"), onePost("y"))

	_, reads := harness.runAll()
	require.Len(t, reads, 2)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 9)

	harness.clock = harness.clock.Add(collectionReaderRecheckEvery + time.Hour)

	hits, otherHits := fed.total(), other.total()
	cycle, _ := harness.cycle()
	require.Equal(t, 5, cycle.Rechecked, "three posts of the first host and both of the second")
	require.Equal(t, 3, fed.total()-hits)
	require.Equal(t, 2, other.total()-otherHits)

	cycle, _ = harness.cycle()
	require.Equal(t, 3, cycle.Rechecked)

	cycle, _ = harness.cycle()
	require.Equal(t, 1, cycle.Rechecked, "the last of the first host")

	cycle, _ = harness.cycle()
	require.Zero(t, cycle.Rechecked)
}

// TestCollectionReader_RecheckStopsWhenTheTimeIsUp makes every check slow and gives the cycle a short budget, and
// checks that it ends the checks at the budget, and that the posts it left are checked in the next cycle
func TestCollectionReader_RecheckStopsWhenTheTimeIsUp(t *testing.T) {

	harness, fed := recheckHarness(t)
	harness.settings.MaxPerHost = 50
	names := make([]string, 0, 20)

	for index := range 20 {
		names = append(names, fmt.Sprintf("p%02d", index))
	}

	storePosts(t, harness, fed, names...)
	fed.slow(40 * time.Millisecond)
	harness.reader.recheckBudget = 150 * time.Millisecond

	cycle, _ := harness.cycle()
	require.Positive(t, cycle.Rechecked)
	require.Less(t, cycle.Rechecked, 10, "the budget ended the cycle's checks")

	left := 20 - cycle.Rechecked
	fed.slow(0)
	harness.reader.recheckBudget = 0

	cycle, _ = harness.cycle()
	require.Equal(t, left, cycle.Rechecked)
}

// TestCollectionReader_RecheckDoesNothingWithTheSwitchOff checks that a domain that turned the reader off sends no
// requests to check posts it keeps
func TestCollectionReader_RecheckDoesNothingWithTheSwitchOff(t *testing.T) {

	harness, fed := recheckHarness(t)
	storePosts(t, harness, fed, "a")
	fed.status("/users/alice/posts/a", 404, nil)
	harness.settings.Enabled = false

	hits := fed.total()
	cycle, _ := harness.cycle()
	require.Zero(t, cycle.Rechecked)
	require.Equal(t, hits, fed.total())
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
}

/******************************************
 * Lookups
 ******************************************/

// TestSavedCollection_SourcesForIgnoresRemovedRows has more removed rows for an account than the lookup reads, and
// one live row after them, and checks that the live row is still found
func TestSavedCollection_SourcesForIgnoresRemovedRows(t *testing.T) {

	harness := newReaderHarness(t)
	const actorID = "https://remote.example/users/alice"

	rows := make([]any, 0, savedMemberMaxOwners)

	for range savedMemberMaxOwners {
		rows = append(rows, bson.M{"_id": primitive.NewObjectID(), "userId": primitive.NewObjectID(), "actorId": actorID, "rank": 1, "removedDate": 5, "createDate": 1, "deleteDate": 0})
	}

	_, err := harness.database.Collection("Recommendation").InsertMany(context.Background(), rows)
	require.NoError(t, err)

	paper := harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", actorID)

	sources := harness.sourcesFor(actorID)
	require.Len(t, sources, 1)
	require.Equal(t, paper, sources[0].OwnerID)
}

// TestAuthorizedMembers_OnlyRowsOthersMaySee checks each way a row is kept off a list that anyone may read
func TestAuthorizedMembers_OnlyRowsOthersMaySee(t *testing.T) {

	row := func(changes func(*model.RecommendationItem)) model.RecommendationItem {

		item := model.RecommendationItem{Recommendation: model.NewRecommendation()}
		item.ActorID = "https://remote.example/users/a"
		item.FeatureState = model.FeatureStateAuthorized
		item.FeatureAuthorization = "https://remote.example/stamps/1"

		if changes != nil {
			changes(&item)
		}

		return item
	}

	require.Len(t, authorizedMembers([]model.RecommendationItem{row(nil)}), 1)

	for name, changes := range map[string]func(*model.RecommendationItem){
		"removed":        func(item *model.RecommendationItem) { item.RemovedDate = 5 },
		"opted out":      func(item *model.RecommendationItem) { item.IsOptedOut = true },
		"ineligible":     func(item *model.RecommendationItem) { item.IsIneligible = true },
		"unverified":     func(item *model.RecommendationItem) { item.IsUnverified = true },
		"not authorized": func(item *model.RecommendationItem) { item.FeatureState = model.FeatureStatePending },
		"no stamp":       func(item *model.RecommendationItem) { item.FeatureAuthorization = "" },
	} {
		require.Empty(t, authorizedMembers([]model.RecommendationItem{row(changes)}), name)
	}
}

/******************************************
 * Audiences
 ******************************************/

// TestCollectionReader_AudiencesAreWorkedOutInGroups gives a Collection more savers than one group holds, most of
// them Users who do not exist, around two who do, one of whom the owner blocks
func TestCollectionReader_AudiencesAreWorkedOutInGroups(t *testing.T) {

	harness := newReaderHarness(t)
	paper := harness.owner("paper")
	welcome := harness.saver("welcome")
	blocked := harness.saver("blocked")
	owner := harness.saver("owner")

	profileURL := "https://local.example/@blocked"

	_, err := harness.database.Collection("Rule").InsertOne(context.Background(), map[string]any{
		"_id": primitive.NewObjectID(), "userId": paper, "type": model.RuleTypeActor, "action": model.RuleActionBlock,
		"trigger": profileURL, "matchKey": model.RuleMatchKey(model.RuleTypeActor, profileURL), "expireDate": 0, "deleteDate": 0,
	})
	require.NoError(t, err)

	// Ids that sort before and after every real one, so the real ones sit in a later group than the first
	fake := func(first byte, index int) primitive.ObjectID {
		var id primitive.ObjectID
		id[0] = first
		binary.BigEndian.PutUint32(id[8:], uint32(index))
		return id
	}

	savers := []primitive.ObjectID{welcome, blocked}

	for index := range collectionAudienceChunk + 20 {
		savers = append(savers, fake(0x00, index), fake(0xff, index))
	}

	sources := []SavedMemberSource{
		{CollectionID: paper.Hex(), OwnerID: paper, SaverIDs: savers},
		{CollectionID: owner.Hex(), OwnerID: owner, SaverIDs: []primitive.ObjectID{owner, welcome}},
		{CollectionID: fake(0x11, 1).Hex(), OwnerID: fake(0x11, 1), SaverIDs: []primitive.ObjectID{welcome}},
	}

	session := harness.plainSession()
	audiences, err := harness.reader.audiences(session, sources, harness.clock)
	require.NoError(t, err)

	byUser := make(map[primitive.ObjectID][]string)

	for _, audience := range audiences {
		byUser[audience.userID] = audience.collectionIDs
	}

	require.Len(t, byUser, 2, "Users that do not exist are skipped, and so is the one the owner blocks")
	require.ElementsMatch(t, []string{paper.Hex(), owner.Hex()}, byUser[welcome], "a Collection whose owner is gone reaches no one")
	require.Equal(t, []string{owner.Hex()}, byUser[owner], "someone's own Collection is never refused them")
	require.NotContains(t, byUser, blocked)
}

// TestCollectionReader_APostKeepsEveryCollectionThatNamesIt checks that a User who saved more Collections than the
// old cap on a NewsItem's list holds still has every one of them on the post
func TestCollectionReader_APostKeepsEveryCollectionThatNamesIt(t *testing.T) {

	require.GreaterOrEqual(t, model.NewsItemMaxCollectionIDs, SavedCollectionMaxPerUser, "a NewsItem must be able to name every Collection a User may save")

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")
	harness.saver("reader")
	total := 70

	for index := range total {
		name := fmt.Sprintf("paper%d", index)
		harness.owner(name)
		harness.feature(name, alice)
		harness.save("reader", name)
	}

	harness.publish(fed, "alice", 10, onePost("a"))
	harness.settings.MaxMembers = 30

	_, reads := harness.runAll()
	require.Len(t, reads, 1)

	items := harness.newsItems(harness.savers["reader"])
	require.Len(t, items, 1)
	require.Len(t, items[0].CollectionIDs, total)
}
