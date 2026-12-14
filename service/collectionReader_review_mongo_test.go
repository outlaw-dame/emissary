package service

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests cover the behavior the review of the saved Collection reader asked for: who a document is, what a
// refusal does, what a stop point may skip, and how stored posts are kept honest.  They run against the local
// replica set with the same fake servers as the rest of the reader's tests.

// republishActor replaces an account's own document, with extra properties, and leaves its outbox alone
func (harness *readerHarness) republishActor(fed *fedServer, name string, extra mapof.Any) {

	document := mapof.Any{"id": fed.actorID(name), "type": "Person", "outbox": fed.actorID(name) + "/outbox"}

	for key, value := range extra {
		document[key] = value
	}

	fed.serve("/users/"+name, document)
}

// sourcesFor returns the Collections that carry an account right now
func (harness *readerHarness) sourcesFor(actorID string) []SavedMemberSource {

	harness.t.Helper()

	sources, err := harness.reader.savedCollectionService.SourcesFor(harness.plainSession(), actorID)
	require.NoError(harness.t, err)

	return sources
}

// profileDocument returns the stored RemoteProfile of an account as the database holds it
func (harness *readerHarness) profileDocument(actorID string) bson.M {

	harness.t.Helper()

	var result bson.M
	require.NoError(harness.t, harness.database.Collection("RemoteProfile").FindOne(context.Background(), bson.M{"actorId": actorID}).Decode(&result))

	return result
}

/******************************************
 * Who the document is
 ******************************************/

// TestCollectionReader_ActorDocumentMustBeTheMember has the member's address answer with another account's
// document from the same server: nothing is read, nothing is stored, and the failure is recorded.  Then a
// good read checks that posts are attributed to the member's id, so the self-heal pass keeps them.
func TestCollectionReader_ActorDocumentMustBeTheMember(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	paper := harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	// The address names alice, but the document that comes back is bob's
	fed.serve("/users/alice", mapof.Any{"id": fed.actorID("bob"), "type": "Person", "outbox": alice + "/outbox"})

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.True(t, reads[0].Failed)
	require.Zero(t, reads[0].Saved)
	require.Zero(t, fed.hitsFor("/users/alice/outbox"), "the outbox of a document that is not the member's is not read")
	require.Empty(t, harness.newsItems(harness.savers["reader"]))
	require.Equal(t, 1, harness.row(alice).Failures)

	// A good document: the posts are the member's, and a reconcile finds nothing to take back
	harness.republishActor(fed, "alice", nil)
	harness.clock = harness.clock.Add(48 * time.Hour)

	_, reads = harness.runAll()
	require.Len(t, reads, 1)
	require.Equal(t, 1, reads[0].Saved)

	items := harness.newsItems(harness.savers["reader"])
	require.Len(t, items, 1)
	require.Equal(t, alice, items[0].Origin.URL)

	removed, err := harness.reader.savedCollectionService.ReconcileCollection(harness.plainSession(), paper.Hex())
	require.NoError(t, err)
	require.Zero(t, removed)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
}

// TestCollectionReader_TheDocumentJustReadCanWithdrawAMember has a member's own document say it no longer wants
// to be carried: nothing new is stored, what was stored goes, and the profile keeps the answer
func TestCollectionReader_TheDocumentJustReadCanWithdrawAMember(t *testing.T) {

	cases := map[string]mapof.Any{
		"discoverable false": {"discoverable": false},
		"indexable false":    {"indexable": false},
		"moved away":         {"movedTo": "https://elsewhere.example/users/alice"},
		"suspended":          {"suspended": true},
	}

	for name, changes := range cases {

		t.Run(name, func(t *testing.T) {

			harness := newReaderHarness(t)
			fed := newFedServer(t)
			alice := fed.actorID("alice")

			harness.owner("paper")
			harness.saver("reader")
			harness.save("reader", "paper")
			harness.feature("paper", alice)
			harness.publish(fed, "alice", 10, onePost("a"))

			_, reads := harness.runAll()
			require.Equal(t, 1, reads[0].Saved)
			require.Len(t, harness.newsItems(harness.savers["reader"]), 1)

			// A new post, and a document that says no
			harness.clock = harness.clock.Add(5 * time.Hour)
			harness.publish(fed, "alice", 10, onePost("b"), onePost("a"))
			harness.republishActor(fed, "alice", changes)
			outboxHits := fed.hitsFor("/users/alice/outbox")

			_, reads = harness.runAll()
			require.Len(t, reads, 1)
			require.False(t, reads[0].Failed, "the read itself went well")
			require.Zero(t, reads[0].Saved)
			require.Zero(t, reads[0].Seen)
			require.Equal(t, outboxHits, fed.hitsFor("/users/alice/outbox"), "no posts are read from an account that says no")
			require.Empty(t, harness.newsItems(harness.savers["reader"]), "and what was stored goes")

			row := harness.row(alice)
			require.Zero(t, row.Failures)
			require.Equal(t, harness.clock.Add(collectionReaderCadence).Unix(), row.NextFetch, "it is looked at again on the normal schedule")
		})
	}
}

// TestCollectionReader_TheProfileKeepsAWithdrawal checks the stored profile after the document said no
func TestCollectionReader_TheProfileKeepsAWithdrawal(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))
	harness.republishActor(fed, "alice", mapof.Any{"discoverable": false, "movedTo": "https://elsewhere.example/users/alice"})

	harness.runAll()

	profile := harness.profileDocument(alice)
	require.Equal(t, false, profile["discoverable"])
	require.Equal(t, "https://elsewhere.example/users/alice", profile["movedTo"])
}

/******************************************
 * A refusal is not a removal
 ******************************************/

// TestCollectionReader_RefusalsKeepAMemberAndAMissingRunDoesNot checks what each answer does to the member's place
// on the list: a 401 or 403 never removes it, 404s remove it only as a run of three, an answer in between ends
// the run, and a 410 removes it at once
func TestCollectionReader_RefusalsKeepAMemberAndAMissingRunDoesNot(t *testing.T) {

	read := func(harness *readerHarness) {
		harness.clock = harness.clock.Add(48 * time.Hour)
		harness.runAll()
	}

	setup := func(t *testing.T) (*readerHarness, *fedServer, string) {

		harness := newReaderHarness(t)
		fed := newFedServer(t)
		alice := fed.actorID("alice")

		harness.owner("paper")
		harness.saver("reader")
		harness.save("reader", "paper")
		harness.feature("paper", alice)

		return harness, fed, alice
	}

	t.Run("refused", func(t *testing.T) {

		harness, fed, alice := setup(t)

		for _, code := range []int{401, 403, 401, 403} {
			fed.status("/users/alice", code, nil)
			read(harness)
			require.Len(t, harness.sourcesFor(alice), 1, "answer %d", code)
		}
	})

	t.Run("not found", func(t *testing.T) {

		harness, fed, alice := setup(t)
		fed.status("/users/alice", 404, nil)

		for count := 1; count < model.RemoteProfileGoneAfter; count++ {
			read(harness)
			require.EqualValues(t, count, harness.profileDocument(alice)["unavailableCount"])
			require.Len(t, harness.sourcesFor(alice), 1, "%d missing answers in a row is not gone", count)
		}

		read(harness)
		require.Empty(t, harness.sourcesFor(alice), "a run of missing answers takes the member off the list")

		cycle, tasks := harness.cycle()
		require.Zero(t, cycle.Members)
		require.Empty(t, tasks)
	})

	t.Run("a good read ends the run", func(t *testing.T) {

		harness, fed, alice := setup(t)
		fed.status("/users/alice", 404, nil)

		for range model.RemoteProfileGoneAfter - 1 {
			read(harness)
		}

		harness.publish(fed, "alice", 10, onePost("a"))
		read(harness)

		profile := harness.profileDocument(alice)
		require.Equal(t, false, profile["isUnavailable"])
		require.NotContains(t, profile, "unavailableCount")
		require.NotContains(t, profile, "unavailableCode")

		fed.status("/users/alice", 404, nil)

		for range model.RemoteProfileGoneAfter - 1 {
			read(harness)
		}

		require.Len(t, harness.sourcesFor(alice), 1, "the earlier 404s no longer count")
	})

	t.Run("gone", func(t *testing.T) {

		harness, fed, alice := setup(t)
		fed.status("/users/alice", 410, nil)
		read(harness)

		require.Empty(t, harness.sourcesFor(alice), "one 410 is enough")
		require.Equal(t, model.CollectionMemberStatusGone, harness.row(alice).Status)
	})
}

/******************************************
 * A task another task holds
 ******************************************/

// TestCollectionReader_AHeldMemberIsNotReadTwice has a second copy of a task start while another holds the
// account: it reads nothing, and the holder alone can finish the row
func TestCollectionReader_AHeldMemberIsNotReadTwice(t *testing.T) {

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

	// Another task takes the row Index leased
	taken, err := queries.CollectionMemberTake(context.Background(), harness.plainSession().Collection("CollectionMember"), alice, harness.clock.Unix(), harness.clock.Unix()+600, "someone-else")
	require.NoError(t, err)
	require.True(t, taken)

	read := harness.run(tasks[0])
	require.True(t, read.Skipped)
	require.Zero(t, fed.total(), "nothing was fetched")
	require.Equal(t, "someone-else", harness.row(alice).LeaseOwner, "and the other task's lease was left alone")

	// Once that lease has run out, the task can take the row
	harness.clock = harness.clock.Add(time.Hour)
	read = harness.run(tasks[0])
	require.False(t, read.Skipped)
	require.Equal(t, 1, read.Saved)
	require.Empty(t, harness.row(alice).LeaseOwner)
}

/******************************************
 * Consent that changes during a read
 ******************************************/

// TestCollectionReader_ConsentWithdrawnDuringAReadTakesPostsBack refuses a Collection's consent after the read
// worked out who gets its posts and before it saved them, as a reconcile that ran in that gap would have
func TestCollectionReader_ConsentWithdrawnDuringAReadTakesPostsBack(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.owner("other")
	harness.saver("only")
	harness.saver("both")
	harness.feature("paper", alice)
	harness.feature("other", alice)
	harness.save("only", "paper")
	harness.save("both", "paper")
	harness.save("both", "other")
	harness.publish(fed, "alice", 10, onePost("a"))

	harness.reader.afterAudiences = func() {
		_, err := harness.database.Collection("Recommendation").UpdateOne(context.Background(),
			bson.M{"userId": harness.owners["paper"], "actorId": alice}, bson.M{"$set": bson.M{"featureState": model.FeatureStateRefused}})
		require.NoError(t, err)
	}

	_, reads := harness.runAll()
	require.Len(t, reads, 1)

	require.Empty(t, harness.newsItems(harness.savers["only"]), "the only Collection that brought it stopped carrying it")

	items := harness.newsItems(harness.savers["both"])
	require.Len(t, items, 1)
	require.Equal(t, []string{harness.owners["other"].Hex()}, []string(items[0].CollectionIDs), "the other Collection still does")
}

/******************************************
 * Index
 ******************************************/

// TestCollectionReader_IndexWithTheSwitchOffReadsNothingWhenNothingIsStored checks that a domain that never used
// the reader pays for no scan of saves and lists, and that one with a stored post still gets the cleanup
func TestCollectionReader_IndexWithTheSwitchOffReadsNothingWhenNothingIsStored(t *testing.T) {

	harness := newReaderHarness(t)
	harness.settings.Enabled = false
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	// A saved Collection exists, but with no service to read it any scan of the saves would panic
	scanner := harness.reader.savedCollectionService
	harness.reader.savedCollectionService = nil

	session, _ := harness.session()

	require.NotPanics(t, func() {
		cycle, err := harness.reader.Index(session)
		require.NoError(t, err)
		require.Equal(t, CollectionReaderCycle{}, cycle)
	})

	// An item a Collection brought is a reason to look
	_, err := harness.database.Collection("NewsFeed").InsertOne(context.Background(), bson.M{
		"_id": primitive.NewObjectID(), "userId": primitive.NewObjectID(), "url": "https://a.example/1", "origin": bson.M{"type": "COLLECTION"}, "deleteDate": 0,
	})
	require.NoError(t, err)

	require.Panics(t, func() { _, _ = harness.reader.Index(session) }, "the scan runs once there is something to take back")

	harness.reader.savedCollectionService = scanner
	_, err = harness.reader.Index(session)
	require.NoError(t, err)
}

// TestCollectionReader_IndexIgnoresIdsThatAreNotWebAddresses checks that a member id this server could not fetch
// is given no row and no task
func TestCollectionReader_IndexIgnoresIdsThatAreNotWebAddresses(t *testing.T) {

	harness := newReaderHarness(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", "urn:example:someone")
	harness.feature("paper", "ftp://files.example/users/a")
	harness.feature("paper", "https://user:secret@host.example/users/a")

	cycle, tasks := harness.cycle()
	require.Zero(t, cycle.Members)
	require.Empty(t, tasks)
	require.Zero(t, harness.rowCount())
}

// TestCollectionReader_ABusyServerDoesNotStarveTheOthers has more due accounts on one server than the cycle may
// look at, all of them waiting longer than three accounts elsewhere
func TestCollectionReader_ABusyServerDoesNotStarveTheOthers(t *testing.T) {

	harness := newReaderHarness(t)
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	actors := make([]string, 0)

	for index := range 30 {
		actors = append(actors, fmt.Sprintf("http://busy.example/users/m%d", index))
	}

	for _, host := range []string{"alpha", "beta", "gamma"} {
		actors = append(actors, fmt.Sprintf("http://%s.example/users/m", host))
	}

	for _, actor := range actors {
		harness.feature("paper", actor)
	}

	harness.seedRows(actors)
	harness.settings.MaxMembers = 5
	harness.settings.MaxPerHost = 2

	cycle, tasks := harness.cycle()
	require.Equal(t, 5, cycle.Queued)

	queued := queuedActors(tasks)
	require.Contains(t, queued, "http://alpha.example/users/m")
	require.Contains(t, queued, "http://beta.example/users/m")
	require.Contains(t, queued, "http://gamma.example/users/m")

	busy := 0

	for _, actor := range queued {
		if strings.HasPrefix(actor, "http://busy.example/") {
			busy++
		}
	}

	require.Equal(t, 2, busy, "the busy server is held to its cap")
}
