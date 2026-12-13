package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// TestCollectionReader_AFailedReadLetsGoOfTheLease makes a read fail after it took the row (its session runs out
// while it saves posts), and checks that the row is free again and the queue's retry reads the account.
func TestCollectionReader_AFailedReadLetsGoOfTheLease(t *testing.T) {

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
	require.NotZero(t, harness.row(alice).LeaseUntil, "Index leased the row")

	// The session's deadline runs out after the audience is worked out, so the saves fail
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	session, err := harness.server.Session(ctx)
	require.NoError(t, err)

	harness.reader.afterAudiences = cancel

	_, err = harness.reader.ReadMember(session, alice)
	require.Error(t, err, "a database fault is returned, so the queue tries again")

	harness.reader.afterAudiences = nil

	row := harness.row(alice)
	require.Empty(t, row.LeaseOwner, "the failed read let go of the row")
	require.Zero(t, row.LeaseUntil)
	require.Zero(t, row.LastFetched, "and wrote nothing about the read")

	// The queue's retry now reads
	read := harness.run(tasks[0])
	require.False(t, read.Skipped)
	require.Equal(t, 1, read.Saved)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
}

// TestCollectionReader_AGoneMemberComesBackWhenItAnswers has a member's server say 410, then answer again a day
// or more later: the cycle looks at the gone account, and the member is back on the list and read again.
func TestCollectionReader_AGoneMemberComesBackWhenItAnswers(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")
	bob := fed.actorID("bob")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.feature("paper", bob)
	harness.publish(fed, "alice", 10, onePost("a"))
	harness.publish(fed, "bob", 10, onePost("b"))

	fed.status("/users/alice", 410, nil)
	fed.status("/users/bob", 404, nil)

	for range model.RemoteProfileGoneAfter {
		harness.clock = harness.clock.Add(48 * time.Hour)
		harness.runAll()
	}

	require.Empty(t, harness.sourcesFor(alice))
	require.Empty(t, harness.sourcesFor(bob))

	// Neither server answers yet: both stay gone, and a 404 counts as one more miss
	harness.clock = harness.clock.Add(48 * time.Hour)
	cycle, tasks := harness.cycle()
	require.Zero(t, cycle.Revived)
	require.Empty(t, tasks)
	require.Empty(t, harness.sourcesFor(alice))

	// Alice's server answers with another account's document, which is not evidence about alice
	fed.serve("/users/alice", mapof.Any{"id": bob, "type": "Person", "outbox": alice + "/outbox"})
	harness.clock = harness.clock.Add(48 * time.Hour)
	cycle, _ = harness.cycle()
	require.Zero(t, cycle.Revived)
	require.Empty(t, harness.sourcesFor(alice))

	// Alice's own document comes back
	harness.publish(fed, "alice", 10, onePost("a"))
	harness.clock = harness.clock.Add(48 * time.Hour)
	cycle, _ = harness.cycle()
	require.Equal(t, 1, cycle.Revived)
	require.Len(t, harness.sourcesFor(alice), 1)
	require.Empty(t, harness.sourcesFor(bob), "bob is still gone")

	profile := harness.profileDocument(alice)
	require.Equal(t, false, profile["isUnavailable"])
	require.NotContains(t, profile, "unavailableCount")

	// The next cycle makes a row for her and reads her again
	harness.clock = harness.clock.Add(time.Hour)
	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.Equal(t, 1, reads[0].Saved)
}

// TestRemoteProfileGoneActors_SelectsOnlyStaleGoneProfiles checks which stored profiles the revival looks at:
// gone ones (a 410, or enough 404s) not fetched since the cutoff, the longest unread first and bounded
func TestRemoteProfileGoneActors_SelectsOnlyStaleGoneProfiles(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewServer(database)

	session, err := collection.Session(ctx)
	require.NoError(t, err)

	profile := func(actorID string, code int, count int, fetched int64, unavailable bool) bson.M {
		return bson.M{"actorId": actorID, "deleteDate": 0, "isUnavailable": unavailable, "unavailableCode": code, "unavailableCount": count, "fetchedDate": fetched}
	}

	_, err = database.Collection("RemoteProfile").InsertMany(ctx, []any{
		profile("https://a.example/gone-old", 410, 1, 100, true),
		profile("https://a.example/gone-newer", 410, 1, 200, true),
		profile("https://a.example/gone-recent", 410, 1, 9000, true),
		profile("https://a.example/missing-three", 404, model.RemoteProfileGoneAfter, 150, true),
		profile("https://a.example/missing-two", 404, model.RemoteProfileGoneAfter-1, 100, true),
		profile("https://a.example/refused", 403, 5, 100, true),
		profile("https://a.example/fine", 410, 1, 100, false),
	})
	require.NoError(t, err)

	actorIDs, err := queries.RemoteProfileGoneActors(ctx, session.Collection("RemoteProfile"), 1000, 10)
	require.NoError(t, err)
	require.Equal(t, []string{"https://a.example/gone-old", "https://a.example/missing-three", "https://a.example/gone-newer"}, actorIDs)

	actorIDs, err = queries.RemoteProfileGoneActors(ctx, session.Collection("RemoteProfile"), 1000, 2)
	require.NoError(t, err)
	require.Len(t, actorIDs, 2, "the limit holds")
}
