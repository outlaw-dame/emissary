package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests cover the reader running by default: what Index does on a server where nobody saved anything, and that
// the domain's own switch is honored at the Index level for a missing value, an explicit "off" and an explicit "on".

// settingsFor returns the reader's settings the way a Domain with this data would give them
func settingsFor(data mapof.String) model.SavedCollectionReaderSettings {
	domain := model.NewDomain()
	domain.Data = data
	return domain.SavedCollectionReader()
}

// seedGoneProfile stores a profile that counts as gone and is long overdue for a look, so any cycle that reaches the
// revival would ask the account's server for its document
func (harness *readerHarness) seedGoneProfile(actorID string) {

	harness.t.Helper()

	_, err := harness.database.Collection("RemoteProfile").InsertOne(context.Background(), bson.M{
		"actorId": actorID, "deleteDate": 0, "isUnavailable": true, "unavailableCode": 410, "unavailableCount": 1, "fetchedDate": int64(100),
	})

	require.NoError(harness.t, err)
}

// snapshot returns every row of the collections the reader writes to, so a test can say nothing changed
func (harness *readerHarness) snapshot() map[string][]bson.M {

	harness.t.Helper()

	result := make(map[string][]bson.M)

	for _, name := range []string{"CollectionMember", "NewsFeed", "RemoteProfile", "SavedCollection"} {

		cursor, err := harness.database.Collection(name).Find(context.Background(), bson.M{})
		require.NoError(harness.t, err)

		rows := make([]bson.M, 0)
		require.NoError(harness.t, cursor.All(context.Background(), &rows))
		result[name] = rows
	}

	return result
}

// TestCollectionReader_NothingSavedIsANoOp checks that a default-on server where nobody saved a Collection does not
// write, queue or fetch anything.  The gone profile is the bait: the cycle would ask its server for a document if it
// reached the revival.  The same bait is taken as soon as there is a save, so the test fails if the shortcut goes.
func TestCollectionReader_NothingSavedIsANoOp(t *testing.T) {

	harness := newReaderHarness(t)
	harness.settings = settingsFor(nil)
	require.True(t, harness.settings.Enabled)

	fed := newFedServer(t)
	ghost := fed.actorID("ghost")
	alice := fed.actorID("alice")

	fed.serve("/users/ghost", mapof.Any{"id": ghost, "type": "Person", "outbox": ghost + "/outbox"})
	harness.seedGoneProfile(ghost)

	before := harness.snapshot()

	for range 3 {
		session, spool := harness.session()
		cycle, err := harness.reader.Index(session)
		require.NoError(t, err)
		require.Equal(t, CollectionReaderCycle{}, cycle)
		require.Empty(t, spool.Drain(), "nothing is queued")
	}

	require.Zero(t, fed.total(), "no server is asked for anything")
	require.Equal(t, before, harness.snapshot(), "nothing is written")

	// The first save wakes the cycle up, and the same cycle then looks at the gone account
	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	cycle, tasks := harness.cycle()
	require.Equal(t, 1, cycle.Queued)
	require.Len(t, tasks, 1)
	require.Equal(t, 1, fed.hitsFor("/users/ghost"), "the full cycle ran")
}

// TestCollectionReader_LeftoverRowsAreStillSwept checks that a server with no saves but a row from an earlier
// time still removes the row once it has sat idle, and then goes quiet
func TestCollectionReader_LeftoverRowsAreStillSwept(t *testing.T) {

	harness := newReaderHarness(t)
	harness.settings = settingsFor(nil)
	fed := newFedServer(t)

	harness.seedRows([]string{fed.actorID("old"), fed.actorID("older")})
	require.EqualValues(t, 2, harness.rowCount())

	cycle, tasks := harness.cycle()
	require.Equal(t, 2, cycle.Idle)
	require.Empty(t, tasks)
	require.Zero(t, harness.rowCount())

	// Now there is nothing left, so the next cycle is a no-op
	before := harness.snapshot()
	cycle, tasks = harness.cycle()
	require.Equal(t, CollectionReaderCycle{}, cycle)
	require.Empty(t, tasks)
	require.Equal(t, before, harness.snapshot())
	require.Zero(t, fed.total())
}

// TestCollectionReader_StoredPostsAreStillCheckedWithoutSaves checks that a post a Collection brought, left behind
// after the last save went away, is still looked at and taken off when its page is gone
func TestCollectionReader_StoredPostsAreStillCheckedWithoutSaves(t *testing.T) {

	harness := newReaderHarness(t)
	harness.settings = settingsFor(nil)
	fed := newFedServer(t)

	post := fed.URL + "/users/alice/posts/gone"

	_, err := harness.database.Collection("NewsFeed").InsertOne(context.Background(), bson.M{
		"_id": primitive.NewObjectID(), "userId": primitive.NewObjectID(), "url": post, "deleteDate": 0,
		"origin": bson.M{"type": "COLLECTION", "url": fed.actorID("alice")},
	})
	require.NoError(t, err)

	harness.clock = time.Now()
	harness.cycle()

	require.Equal(t, 1, fed.hitsFor("/users/alice/posts/gone"), "the post was looked at")

	count, err := harness.database.Collection("NewsFeed").CountDocuments(context.Background(), bson.M{"deleteDate": 0})
	require.NoError(t, err)
	require.Zero(t, count, "a post whose page is gone is taken off")
}

// TestCollectionReader_DomainSwitchAtIndexLevel runs the same saved account through a domain with no setting, with
// "on", and with each off word, and checks what Index does in each
func TestCollectionReader_DomainSwitchAtIndexLevel(t *testing.T) {

	cases := []struct {
		name string
		data mapof.String
		runs bool
	}{
		{"no data at all", nil, true},
		{"empty data", mapof.String{}, true},
		{"empty value", mapof.String{model.DomainDataSavedCollectionReader: ""}, true},
		{"explicit on", mapof.String{model.DomainDataSavedCollectionReader: "on"}, true},
		{"explicit on with odd case", mapof.String{model.DomainDataSavedCollectionReader: " On "}, true},
		{"explicit off", mapof.String{model.DomainDataSavedCollectionReader: "off"}, false},
		{"explicit false", mapof.String{model.DomainDataSavedCollectionReader: "false"}, false},
		{"explicit disabled", mapof.String{model.DomainDataSavedCollectionReader: " DISABLED "}, false},
	}

	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {

			harness := newReaderHarness(t)
			harness.settings = settingsFor(testCase.data)
			fed := newFedServer(t)
			alice := fed.actorID("alice")

			harness.owner("paper")
			harness.saver("reader")
			harness.save("reader", "paper")
			harness.feature("paper", alice)
			harness.publish(fed, "alice", 10, onePost("a"))

			require.Equal(t, testCase.runs, harness.reader.Enabled())

			cycle, tasks := harness.cycle()

			if !testCase.runs {
				require.Equal(t, CollectionReaderCycle{}, cycle)
				require.Empty(t, tasks)
				require.Zero(t, harness.rowCount())
				require.Zero(t, fed.total())
				return
			}

			require.Equal(t, 1, cycle.Queued)
			require.Len(t, tasks, 1)

			read := harness.run(tasks[0])
			require.Equal(t, 1, read.Saved)
			require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
		})
	}
}
