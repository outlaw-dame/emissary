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

	// The failure counts like any other: the account waits out the first backoff before it is read again
	require.Equal(t, 1, row.Failures)
	require.Equal(t, harness.clock.Add(backoffDelay(1)).Unix(), row.NextFetch)

	read := harness.run(tasks[0])
	require.True(t, read.Skipped, "the queue's retry finds the account not due")

	harness.clock = harness.clock.Add(backoffDelay(1) + time.Second)
	_, tasks = harness.cycle()
	require.Len(t, tasks, 1)
	read = harness.run(tasks[0])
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

// TestCollectionReader_StuckGoneAccountsDoNotStarveTheRest has five gone accounts whose servers keep failing and
// a sixth that answers.  Each look counts whatever the outcome, so the five do not hold the front of the line.
func TestCollectionReader_StuckGoneAccountsDoNotStarveTheRest(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")

	names := []string{"stuck1", "stuck2", "stuck3", "stuck4", "stuck5", "late"}

	for _, name := range names {
		harness.feature("paper", fed.actorID(name))
		harness.publish(fed, name, 10, onePost(name))
		fed.status("/users/"+name, 410, nil)
	}

	// One host may be read only so many times per cycle, so it takes a few cycles to meet them all
	for range 3 {
		harness.clock = harness.clock.Add(48 * time.Hour)
		harness.runAll()
	}

	// The stuck accounts were fetched longest ago, the one that will answer most recently
	for index, name := range names {
		_, err := harness.database.Collection("RemoteProfile").UpdateOne(context.Background(),
			bson.M{"actorId": fed.actorID(name)}, bson.M{"$set": bson.M{"fetchedDate": int64(100 + index)}, "$unset": bson.M{"lastLookedDate": ""}})
		require.NoError(t, err)
		require.Empty(t, harness.sourcesFor(fed.actorID(name)), "%s is gone", name)
	}

	for _, name := range names[:5] {
		fed.status("/users/"+name, 500, nil)
	}

	harness.publish(fed, "late", 10, onePost("late"))

	// The first cycle looks at the five that fail, and revives nobody
	harness.clock = harness.clock.Add(48 * time.Hour)
	hits := fed.hitsFor("/users/late")
	cycle, _ := harness.cycle()
	require.Zero(t, cycle.Revived)
	require.Equal(t, hits, fed.hitsFor("/users/late"), "the sixth waits its turn")

	// The next cycle skips them, since they were just looked at, and reaches the sixth
	harness.clock = harness.clock.Add(time.Hour)
	cycle, _ = harness.cycle()
	require.Equal(t, 1, cycle.Revived)
	require.Len(t, harness.sourcesFor(fed.actorID("late")), 1)
	require.Empty(t, harness.sourcesFor(fed.actorID("stuck1")))
}

// TestCollectionReader_ARevivedAccountThatWithdrewIsNotCounted has a gone account answer with a document that says
// it moved.  The profile is refreshed, so the lists follow it, but it is not counted as brought back.
func TestCollectionReader_ARevivedAccountThatWithdrewIsNotCounted(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))
	fed.status("/users/alice", 410, nil)

	harness.clock = harness.clock.Add(48 * time.Hour)
	harness.runAll()
	require.Empty(t, harness.sourcesFor(alice))

	harness.republishActor(fed, "alice", mapof.Any{"movedTo": fed.actorID("bob")})
	harness.clock = harness.clock.Add(48 * time.Hour)
	cycle, _ := harness.cycle()

	require.Zero(t, cycle.Revived)
	require.Empty(t, harness.sourcesFor(alice), "a moved account stays off the lists")
}

// TestRemoteProfileMarkLooked_OnlyStampsGoneProfiles checks that a look is recorded on a profile that is still
// unavailable without touching its fetch date or miss count, that a profile that is no longer unavailable is left
// alone, and that the look sends the account behind the others in RemoteProfileGoneActors.
func TestRemoteProfileMarkLooked_OnlyStampsGoneProfiles(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewServer(database)

	session, err := collection.Session(ctx)
	require.NoError(t, err)

	profile := func(actorID string, unavailable bool, fetched int64) bson.M {
		return bson.M{"actorId": actorID, "deleteDate": 0, "isUnavailable": unavailable, "unavailableCode": 410, "unavailableCount": 2, "fetchedDate": fetched}
	}

	_, err = database.Collection("RemoteProfile").InsertMany(ctx, []any{
		profile("https://a.example/first", true, 100),
		profile("https://a.example/second", true, 200),
		profile("https://a.example/back", false, 100),
	})
	require.NoError(t, err)

	remote := session.Collection("RemoteProfile")

	for _, actorID := range []string{"https://a.example/first", "https://a.example/back"} {
		require.NoError(t, queries.RemoteProfileMarkLooked(ctx, remote, actorID, 500))
	}

	var row bson.M
	require.NoError(t, database.Collection("RemoteProfile").FindOne(ctx, bson.M{"actorId": "https://a.example/first"}).Decode(&row))
	require.EqualValues(t, 100, row["fetchedDate"])
	require.EqualValues(t, 2, row["unavailableCount"], "a look is not a miss")
	require.EqualValues(t, 500, row["lastLookedDate"])

	var back bson.M
	require.NoError(t, database.Collection("RemoteProfile").FindOne(ctx, bson.M{"actorId": "https://a.example/back"}).Decode(&back))
	require.NotContains(t, back, "lastLookedDate")

	// The look puts the first account behind the second, and out of the list until the cutoff passes it
	actorIDs, err := queries.RemoteProfileGoneActors(ctx, remote, 1000, 10)
	require.NoError(t, err)
	require.Equal(t, []string{"https://a.example/second", "https://a.example/first"}, actorIDs)

	actorIDs, err = queries.RemoteProfileGoneActors(ctx, remote, 400, 10)
	require.NoError(t, err)
	require.Equal(t, []string{"https://a.example/second"}, actorIDs)
}

// TestCollectionReader_AMemberRevivedInTheFirstWeekIsReadAgain has a member's server say 410 and answer again a
// day later, well inside the week an unused row is kept, and checks that the member's row is not left gone: the
// next cycles read the account and store its posts
func TestCollectionReader_AMemberRevivedInTheFirstWeekIsReadAgain(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))
	fed.status("/users/alice", 410, nil)

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.True(t, reads[0].Failed)
	require.True(t, harness.row(alice).IsGone())

	// The account comes back
	harness.publish(fed, "alice", 10, onePost("a"))
	harness.clock = harness.clock.Add(collectionReaderReviveEvery + time.Hour)

	cycle, _ := harness.cycle()
	require.Equal(t, 1, cycle.Revived)
	require.Len(t, harness.sourcesFor(alice), 1, "back on the list")

	harness.clock = harness.clock.Add(time.Hour)
	_, reads = harness.runAll()
	require.Len(t, reads, 1, "and read again")
	require.False(t, reads[0].Failed)
	require.False(t, harness.row(alice).IsGone())
	require.Len(t, harness.newsItems(harness.savers["reader"]), 1)
}

// TestCollectionReader_AWithdrawnMemberKeepsItsGoneRow has a gone account answer with a document that opts out,
// and checks that its row is left alone: it is not read again
func TestCollectionReader_AWithdrawnMemberKeepsItsGoneRow(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))
	fed.status("/users/alice", 410, nil)
	harness.runAll()

	fed.serve("/users/alice", mapof.Any{"id": alice, "type": "Person", "outbox": alice + "/outbox", "discoverable": false, "indexable": false})
	harness.clock = harness.clock.Add(collectionReaderReviveEvery + time.Hour)

	cycle, _ := harness.cycle()
	require.Zero(t, cycle.Revived, "an account that opted out is not counted as back")
	require.True(t, harness.row(alice).IsGone())
}

// TestCollectionReader_ACarriedAccountDoesNotReconcileItsCollection reads an account that its Collection still
// carries while another account that the Collection dropped has posts in the savers' feeds, and checks that the
// read does not reconcile the Collection (the rotating check does that), so the other account's posts stay
func TestCollectionReader_ACarriedAccountDoesNotReconcileItsCollection(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")
	bob := fed.actorID("bob")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.feature("paper", bob)
	harness.publish(fed, "alice", 10, onePost("a1"))
	harness.publish(fed, "bob", 10, onePost("b1"))

	_, reads := harness.runAll()
	require.Len(t, reads, 2)
	require.Len(t, harness.newsItems(harness.savers["reader"]), 2)

	// Bob leaves the list, and nothing has reconciled yet
	_, err := harness.database.Collection("Recommendation").UpdateMany(context.Background(), bson.M{"actorId": bob}, bson.M{"$set": bson.M{"removedDate": 5}})
	require.NoError(t, err)
	require.Empty(t, harness.sourcesFor(bob))

	harness.publish(fed, "alice", 10, onePost("a2"), onePost("a1"))
	harness.clock = harness.clock.Add(collectionReaderCadence + time.Hour)

	read, err := harness.reader.ReadMember(harness.plainSession(), alice)
	require.NoError(t, err)
	require.Equal(t, 1, read.Saved)
	require.Contains(t, harness.newsURLs(harness.savers["reader"]), bob+"/posts/b1", "this read left the Collection's other accounts to the rotating check")
}

// TestCollectionReader_ARepeatingFaultBacksOffLonger makes the same read fail on three cycles in a row (its session
// runs out while it saves), and checks that the wait grows each time and the account is not offered to the queue
// again before it is over
func TestCollectionReader_ARepeatingFaultBacksOffLonger(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.owner("paper")
	harness.saver("reader")
	harness.save("reader", "paper")
	harness.feature("paper", alice)
	harness.publish(fed, "alice", 10, onePost("a"))

	for attempt := 1; attempt <= 3; attempt++ {

		_, tasks := harness.cycle()
		require.Len(t, tasks, 1, "attempt %d", attempt)

		ctx, cancel := context.WithCancel(context.Background())
		session, err := harness.server.Session(ctx)
		require.NoError(t, err)

		harness.reader.afterAudiences = cancel
		_, err = harness.reader.ReadMember(session, alice)
		require.Error(t, err)
		cancel()

		row := harness.row(alice)
		require.Equal(t, attempt, row.Failures)
		require.Equal(t, harness.clock.Add(backoffDelay(attempt)).Unix(), row.NextFetch)

		// Until the wait is over, no cycle offers the account
		_, tasks = harness.cycle()
		require.Empty(t, tasks)

		harness.clock = harness.clock.Add(backoffDelay(attempt) + time.Second)
	}

	harness.reader.afterAudiences = nil
	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.Equal(t, 1, reads[0].Saved)
	require.Zero(t, harness.row(alice).Failures, "a good read clears the count")
}
