package queries

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// oneServer puts every account on the same server, for tests that are not about the per-server cap
func oneServer(string) string { return "server" }

// These tests run against the local replica set, because the one-row-per-account and one-lease-holder rules
// are the database's.  They skip when none is reachable.

// TestCollectionMember_EnsureMakesOneRow races sixteen servers making the row for one account
func TestCollectionMember_EnsureMakesOneRow(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()

	var wait sync.WaitGroup

	for range 16 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			require.NoError(t, CollectionMemberEnsure(ctx, collection, "https://remote.example/users/a", 100))
		}()
	}

	wait.Wait()

	count, err := database.Collection("CollectionMember").CountDocuments(ctx, bson.M{"actorId": "https://remote.example/users/a"})
	require.NoError(t, err)
	require.EqualValues(t, 1, count)

	known, err := CollectionMemberKnown(ctx, collection, []string{"https://remote.example/users/a", "https://remote.example/users/b"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{"https://remote.example/users/a": true}, known)

	// Making a row that exists changes nothing about it
	require.NoError(t, CollectionMemberEnsure(ctx, collection, "https://remote.example/users/a", 999))

	var row model.CollectionMember
	require.NoError(t, database.Collection("CollectionMember").FindOne(ctx, bson.M{"actorId": "https://remote.example/users/a"}).Decode(&row))
	require.EqualValues(t, 100, row.NextFetch)
	require.Equal(t, model.CollectionMemberStatusOK, row.Status)
}

// TestCollectionMember_ClaimIsExclusive races sixteen servers claiming one due account, and checks that a
// finished read frees it, that a stale holder cannot overwrite a newer one, and that a gone account is never claimed
func TestCollectionMember_ClaimIsExclusive(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()
	const actor = "https://remote.example/users/a"

	require.NoError(t, CollectionMemberEnsure(ctx, collection, actor, 100))

	// Not due yet
	claimed, err := CollectionMemberClaim(ctx, collection, actor, 99, 1000)
	require.NoError(t, err)
	require.False(t, claimed)

	var wait sync.WaitGroup
	results := make(chan bool, 16)

	for range 16 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			won, err := CollectionMemberClaim(ctx, collection, actor, 100, 1000)
			require.NoError(t, err)
			results <- won
		}()
	}

	wait.Wait()
	close(results)

	wins := 0

	for won := range results {
		if won {
			wins++
		}
	}

	require.Equal(t, 1, wins, "exactly one server holds the account")

	// Held accounts are not due, and a held lease that has run out is free again
	due, err := CollectionMemberDue(ctx, collection, []string{actor}, 500, 10, 10, oneServer)
	require.NoError(t, err)
	require.Empty(t, due)

	due, err = CollectionMemberDue(ctx, collection, []string{actor}, 1000, 10, 10, oneServer)
	require.NoError(t, err)
	require.Len(t, due, 1)

	// A claim made at another second still finds the lease live, and takes the row only once it has run out
	claimed, err = CollectionMemberClaim(ctx, collection, actor, 999, 2000)
	require.NoError(t, err)
	require.False(t, claimed, "the first holder's lease runs until 1000")

	// The first holder's task takes the row under its own token, and then its lease runs out
	taken, err := CollectionMemberTake(ctx, collection, actor, 600, 1000, "first")
	require.NoError(t, err)
	require.True(t, taken)

	// The second holder claims it after that, and its task takes it
	claimed, err = CollectionMemberClaim(ctx, collection, actor, 1001, 2000)
	require.NoError(t, err)
	require.True(t, claimed)

	taken, err = CollectionMemberTake(ctx, collection, actor, 1001, 2000, "second")
	require.NoError(t, err)
	require.True(t, taken)

	// The first holder, slow, finishes late: its write is refused
	written, err := CollectionMemberFinish(ctx, collection, actor, "first", 0, bson.M{"failures": 9})
	require.NoError(t, err)
	require.False(t, written)

	written, err = CollectionMemberFinish(ctx, collection, actor, "second", 0, bson.M{"failures": 2, "nextFetch": 5000})
	require.NoError(t, err)
	require.True(t, written)

	var row model.CollectionMember
	require.NoError(t, database.Collection("CollectionMember").FindOne(ctx, bson.M{"actorId": actor}).Decode(&row))
	require.Equal(t, 2, row.Failures)
	require.EqualValues(t, 5000, row.NextFetch)
	require.Zero(t, row.LeaseUntil, "the lease is let go")
	require.Empty(t, row.LeaseOwner)

	var raw bson.M
	require.NoError(t, database.Collection("CollectionMember").FindOne(ctx, bson.M{"actorId": actor}).Decode(&raw))
	require.NotContains(t, raw, "leaseUntil")
	require.NotContains(t, raw, "leaseOwner")

	// Finished with GONE, it is never due or claimed again
	written, err = CollectionMemberClaim(ctx, collection, actor, 5000, 6000)
	require.NoError(t, err)
	require.True(t, written)

	taken, err = CollectionMemberTake(ctx, collection, actor, 5000, 6000, "third")
	require.NoError(t, err)
	require.True(t, taken)

	written, err = CollectionMemberFinish(ctx, collection, actor, "third", 0, bson.M{"status": model.CollectionMemberStatusGone})
	require.NoError(t, err)
	require.True(t, written)

	due, err = CollectionMemberDue(ctx, collection, []string{actor}, 1<<40, 10, 10, oneServer)
	require.NoError(t, err)
	require.Empty(t, due)

	claimed, err = CollectionMemberClaim(ctx, collection, actor, 1<<40, 1<<41)
	require.NoError(t, err)
	require.False(t, claimed)

	require.NoError(t, CollectionMemberDelete(ctx, collection, actor))
	known, err := CollectionMemberKnown(ctx, collection, []string{actor})
	require.NoError(t, err)
	require.Empty(t, known)
}

// TestCollectionMember_TakeFollowsTheLease checks that a Member task can take the row Index leased for it, that a
// second task cannot take a row the first holds, that only the holder's token finishes it, and that a row that
// is gone or not due is never taken
func TestCollectionMember_TakeFollowsTheLease(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()
	const actor = "https://remote.example/users/a"

	require.NoError(t, CollectionMemberEnsure(ctx, collection, actor, 100))

	taken, err := CollectionMemberTake(ctx, collection, actor, 99, 900, "early")
	require.NoError(t, err)
	require.False(t, taken, "not due yet")

	_, err = CollectionMemberTake(ctx, collection, actor, 100, 900, "")
	require.Error(t, err, "a lease needs an owner")

	// Index leased the row to 1000, for the task it queued: that task takes it
	claimed, err := CollectionMemberClaim(ctx, collection, actor, 100, 1000)
	require.NoError(t, err)
	require.True(t, claimed)

	taken, err = CollectionMemberTake(ctx, collection, actor, 200, 1100, "first")
	require.NoError(t, err)
	require.True(t, taken, "Index's lease does not stop the task it queued")

	// A second copy of the task finds the first one's lease live
	taken, err = CollectionMemberTake(ctx, collection, actor, 300, 1200, "second")
	require.NoError(t, err)
	require.False(t, taken, "another task holds the row")

	// Once that lease runs out the row is free again
	taken, err = CollectionMemberTake(ctx, collection, actor, 1100, 2000, "second")
	require.NoError(t, err)
	require.True(t, taken, "a lease that ran out frees the row")

	written, err := CollectionMemberFinish(ctx, collection, actor, "first", 0, bson.M{"nextFetch": 4000})
	require.NoError(t, err)
	require.False(t, written, "the first task no longer holds the row")

	written, err = CollectionMemberFinish(ctx, collection, actor, "", 0, bson.M{"nextFetch": 4000})
	require.NoError(t, err)
	require.False(t, written, "no token finishes nothing")

	written, err = CollectionMemberFinish(ctx, collection, actor, "second", 0, bson.M{"nextFetch": 5000})
	require.NoError(t, err)
	require.True(t, written)

	taken, err = CollectionMemberTake(ctx, collection, actor, 200, 1300, "third")
	require.NoError(t, err)
	require.False(t, taken, "read since, so not due")

	_, err = database.Collection("CollectionMember").UpdateOne(ctx, bson.M{"actorId": actor}, bson.M{"$set": bson.M{"status": model.CollectionMemberStatusGone, "nextFetch": 0}})
	require.NoError(t, err)

	taken, err = CollectionMemberTake(ctx, collection, actor, 9000, 9900, "fourth")
	require.NoError(t, err)
	require.False(t, taken, "a gone account is never taken")
}

// TestCollectionMember_DueKeepsOneServerFromFillingTheAnswer has one server with more due accounts than a page
// holds, all of them waiting longer than three accounts on other servers, and checks that the others are still
// returned and the big server is held to its cap
func TestCollectionMember_DueKeepsOneServerFromFillingTheAnswer(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()

	rows := make([]any, 0, 453)
	ids := make([]string, 0, 453)
	big := make([]string, 0, 450)

	for index := range 450 {
		id := fmt.Sprintf("https://big.example/users/%d", index)
		ids = append(ids, id)
		big = append(big, id)
		rows = append(rows, bson.M{"actorId": id, "status": model.CollectionMemberStatusOK, "nextFetch": 1 + index})
	}

	for index, host := range []string{"https://b.example", "https://c.example", "https://d.example"} {
		id := host + "/users/x"
		ids = append(ids, id)
		rows = append(rows, bson.M{"actorId": id, "status": model.CollectionMemberStatusOK, "nextFetch": 1000 + index})
	}

	_, err := database.Collection("CollectionMember").InsertMany(ctx, rows)
	require.NoError(t, err)

	hostOf := func(actorID string) string { return strings.Join(strings.SplitN(actorID, "/", 4)[:3], "/") }
	due, err := CollectionMemberDue(ctx, collection, ids, 5000, 30, 5, hostOf)
	require.NoError(t, err)

	found := make([]string, 0, len(due))
	fromBig := 0

	for _, row := range due {
		found = append(found, row.ActorID)

		if slices.Contains(big, row.ActorID) {
			fromBig++
		}
	}

	require.Equal(t, 5, fromBig, "the big server is held to its cap, and by its oldest accounts")
	require.Contains(t, found, "https://b.example/users/x")
	require.Contains(t, found, "https://c.example/users/x")
	require.Contains(t, found, "https://d.example/users/x")
	require.Len(t, found, 8)

	// The overall limit still holds
	due, err = CollectionMemberDue(ctx, collection, ids, 5000, 6, 5, hostOf)
	require.NoError(t, err)
	require.Len(t, due, 6)
}

// TestCollectionMember_DueIsOldestFirstAndChunked asks for more actor ids than one query holds
func TestCollectionMember_DueIsOldestFirstAndChunked(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()

	ids := make([]string, 0, 2500)
	rows := make([]any, 0, 2500)

	for index := range 2500 {
		id := "https://remote.example/users/" + string(rune('a'+index%26)) + "-" + model.NewCollectionMember("").CollectionMemberID.Hex()
		ids = append(ids, id)
		rows = append(rows, bson.M{"actorId": id, "status": model.CollectionMemberStatusOK, "nextFetch": 2500 - index})
	}

	_, err := database.Collection("CollectionMember").InsertMany(ctx, rows)
	require.NoError(t, err)

	// Every chunk of 1000 ids returns at most the limit, each oldest first
	due, err := CollectionMemberDue(ctx, collection, ids, 10000, 3, 100, oneServer)
	require.NoError(t, err)
	require.Len(t, due, 9, "three chunks, three rows each")

	known, err := CollectionMemberKnown(ctx, collection, ids)
	require.NoError(t, err)
	require.Len(t, known, 2500)
}

// TestCollectionMember_FinishNeverMatchesARowWithNoOwner checks that a finish with no token writes nothing, even
// to a row that holds an empty token (which only a stray write could leave)
func TestCollectionMember_FinishNeverMatchesARowWithNoOwner(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()

	const actor = "https://remote.example/users/stray"

	_, err := database.Collection("CollectionMember").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "actorId": actor, "leaseOwner": "", "leaseUntil": 9000, "failures": 1, "nextFetch": 1})
	require.NoError(t, err)

	written, err := CollectionMemberFinish(ctx, collection, actor, "", 0, bson.M{"failures": 7})
	require.NoError(t, err)
	require.False(t, written)

	var row bson.M
	require.NoError(t, database.Collection("CollectionMember").FindOne(ctx, bson.M{"actorId": actor}).Decode(&row))
	require.EqualValues(t, 1, row["failures"], "nothing was written")
	require.EqualValues(t, 9000, row["leaseUntil"], "and the lease was not released")
}

// TestCollectionMemberAny says yes only once a row exists
func TestCollectionMemberAny(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()

	found, err := CollectionMemberAny(ctx, collection)
	require.NoError(t, err)
	require.False(t, found)

	require.NoError(t, CollectionMemberEnsure(ctx, collection, "https://remote.example/users/a", 100))

	found, err = CollectionMemberAny(ctx, collection)
	require.NoError(t, err)
	require.True(t, found)
}

func TestSavedCollectionAny(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("SavedCollection")
	ctx := context.Background()

	found, err := SavedCollectionAny(ctx, collection)
	require.NoError(t, err)
	require.False(t, found)

	_, _, err = UpsertSavedCollection(ctx, collection, primitive.NewObjectID(), primitive.NewObjectID().Hex(), 1000)
	require.NoError(t, err)

	found, err = SavedCollectionAny(ctx, collection)
	require.NoError(t, err)
	require.True(t, found)
}

// TestCollectionMember_RewindClearsOnlyTheStopPoint checks that a rewind touches the named accounts' stop points
// and nothing else, skips accounts without a row or a stop point, and works across more than one chunk
func TestCollectionMember_RewindClearsOnlyTheStopPoint(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()

	rows := database.Collection("CollectionMember")
	named := make([]string, 0, collectionMemberRewindChunk+20)

	// More accounts than one chunk holds
	for index := range collectionMemberRewindChunk + 10 {
		actorID := fmt.Sprintf("https://remote.example/users/%04d", index)
		named = append(named, actorID)
		_, err := rows.InsertOne(ctx, bson.M{"actorId": actorID, "status": "OK", "nextFetch": int64(500), "failures": 2, "newestPublished": int64(900), "newestId": "x", "leaseUntil": int64(700), "leaseOwner": "t"})
		require.NoError(t, err)
	}

	// Not named, so left alone
	_, err := rows.InsertOne(ctx, bson.M{"actorId": "https://remote.example/users/bystander", "status": "OK", "newestPublished": int64(900), "newestId": "x"})
	require.NoError(t, err)

	// Named, but it has never been read
	_, err = rows.InsertOne(ctx, bson.M{"actorId": "https://remote.example/users/fresh", "status": "OK", "nextFetch": int64(0)})
	require.NoError(t, err)
	named = append(named, "https://remote.example/users/fresh", "https://remote.example/users/no-row")

	changed, err := CollectionMemberRewind(ctx, collection, named, 10000, 1800)
	require.NoError(t, err)
	require.EqualValues(t, collectionMemberRewindChunk+11, changed, "every named row with a row is stamped, read or not")

	var first model.CollectionMember
	require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": named[0]}).Decode(&first))
	require.Zero(t, first.NewestPublished)
	require.Empty(t, first.NewestID)
	require.EqualValues(t, 500, first.NextFetch)
	require.Equal(t, 2, first.Failures)
	require.EqualValues(t, 700, first.LeaseUntil)
	require.Equal(t, "t", first.LeaseOwner)
	require.EqualValues(t, 10000, first.RewoundAt)

	var last model.CollectionMember
	require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": named[collectionMemberRewindChunk+9]}).Decode(&last))
	require.Zero(t, last.NewestPublished)

	var bystander model.CollectionMember
	require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": "https://remote.example/users/bystander"}).Decode(&bystander))
	require.EqualValues(t, 900, bystander.NewestPublished)

	var untouched model.CollectionMember
	require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": "https://remote.example/users/bystander"}).Decode(&untouched))
	require.Zero(t, untouched.RewoundAt)

	// Nothing named is nothing done
	changed, err = CollectionMemberRewind(ctx, collection, nil, 10000, 1800)
	require.NoError(t, err)
	require.Zero(t, changed)

	// Inside the cooldown a second rewind changes nothing, even though the accounts were read again meanwhile
	_, err = rows.UpdateOne(ctx, bson.M{"actorId": named[0]}, bson.M{"$set": bson.M{"newestPublished": int64(950), "newestId": "y"}})
	require.NoError(t, err)

	changed, err = CollectionMemberRewind(ctx, collection, named, 10000+1800-1, 1800)
	require.NoError(t, err)
	require.Zero(t, changed)

	require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": named[0]}).Decode(&first))
	require.EqualValues(t, 950, first.NewestPublished, "the cooldown keeps the stop point")
	require.EqualValues(t, 10000, first.RewoundAt)

	// Once it has passed, the rewind works again
	changed, err = CollectionMemberRewind(ctx, collection, named, 10000+1800, 1800)
	require.NoError(t, err)
	require.EqualValues(t, collectionMemberRewindChunk+11, changed)

	var again model.CollectionMember
	require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": named[0]}).Decode(&again))
	require.Zero(t, again.NewestPublished)
	require.EqualValues(t, 11800, again.RewoundAt)
}

// TestCollectionMemberFinish_ARewindStopsAStalePointOnly checks that a read which started before a rewind
// cannot write its own stop point, while the rest of its outcome and the release of its lease still go through
func TestCollectionMemberFinish_ARewindStopsAStalePointOnly(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()
	rows := database.Collection("CollectionMember")

	const actor = "https://remote.example/users/a"
	require.NoError(t, CollectionMemberEnsure(ctx, collection, actor, 100))

	load := func() model.CollectionMember {
		var row model.CollectionMember
		require.NoError(t, rows.FindOne(ctx, bson.M{"actorId": actor}).Decode(&row))
		return row
	}

	take := func(now int64, owner string) {
		taken, err := CollectionMemberTake(ctx, collection, actor, now, now+600, owner)
		require.NoError(t, err)
		require.True(t, taken)
	}

	stop := func(published int64) bson.M {
		return bson.M{"failures": 0, "nextFetch": int64(9000), "newestPublished": published, "newestId": "post"}
	}

	// A read of a row that was never rewound writes its stop point
	take(1000, "one")
	written, err := CollectionMemberFinish(ctx, collection, actor, "one", 0, stop(500))
	require.NoError(t, err)
	require.True(t, written)
	require.EqualValues(t, 500, load().NewestPublished)

	// A second read starts, and a save rewinds the row while it runs
	row := load()
	take(10000, "two")
	changed, err := CollectionMemberRewind(ctx, collection, []string{actor}, 10100, 1800)
	require.NoError(t, err)
	require.EqualValues(t, 1, changed)

	// The read finishes with the snapshot it started from: the stop point stays cleared, the rest is written
	written, err = CollectionMemberFinish(ctx, collection, actor, "two", row.RewoundAt, stop(800))
	require.NoError(t, err)
	require.True(t, written, "the lease is let go and the outcome recorded")

	after := load()
	require.Zero(t, after.NewestPublished, "a stale stop point never replaces the rewind")
	require.Empty(t, after.NewestID)
	require.EqualValues(t, 9000, after.NextFetch)
	require.Zero(t, after.LeaseUntil)
	require.Empty(t, after.LeaseOwner)
	require.EqualValues(t, 10100, after.RewoundAt)

	// A read that began after the rewind writes its stop point
	take(20000, "three")
	written, err = CollectionMemberFinish(ctx, collection, actor, "three", after.RewoundAt, stop(900))
	require.NoError(t, err)
	require.True(t, written)
	require.EqualValues(t, 900, load().NewestPublished)

	// A task that lost the lease writes nothing, not even a current stop point
	take(30000, "four")
	take(40000, "five")
	written, err = CollectionMemberFinish(ctx, collection, actor, "four", after.RewoundAt, stop(999))
	require.NoError(t, err)
	require.False(t, written)
	require.EqualValues(t, 900, load().NewestPublished)
}
