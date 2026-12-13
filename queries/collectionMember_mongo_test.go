package queries

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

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
	due, err := CollectionMemberDue(ctx, collection, []string{actor}, 500, 10)
	require.NoError(t, err)
	require.Empty(t, due)

	due, err = CollectionMemberDue(ctx, collection, []string{actor}, 1000, 10)
	require.NoError(t, err)
	require.Len(t, due, 1)

	// The second holder takes it after the first one's lease ran out
	claimed, err = CollectionMemberClaim(ctx, collection, actor, 1001, 2000)
	require.NoError(t, err)
	require.True(t, claimed)

	// The first holder, slow, finishes late: its write is refused
	written, err := CollectionMemberFinish(ctx, collection, actor, 1000, bson.M{"failures": 9}, nil)
	require.NoError(t, err)
	require.False(t, written)

	written, err = CollectionMemberFinish(ctx, collection, actor, 2000, bson.M{"failures": 2, "nextFetch": 5000}, bson.M{"resumeUrl": ""})
	require.NoError(t, err)
	require.True(t, written)

	var row model.CollectionMember
	require.NoError(t, database.Collection("CollectionMember").FindOne(ctx, bson.M{"actorId": actor}).Decode(&row))
	require.Equal(t, 2, row.Failures)
	require.EqualValues(t, 5000, row.NextFetch)
	require.Zero(t, row.LeaseUntil, "the lease is let go")

	var raw bson.M
	require.NoError(t, database.Collection("CollectionMember").FindOne(ctx, bson.M{"actorId": actor}).Decode(&raw))
	require.NotContains(t, raw, "leaseUntil")

	// Finished with GONE, it is never due or claimed again
	written, err = CollectionMemberClaim(ctx, collection, actor, 5000, 6000)
	require.NoError(t, err)
	require.True(t, written)

	written, err = CollectionMemberFinish(ctx, collection, actor, 6000, bson.M{"status": model.CollectionMemberStatusGone}, nil)
	require.NoError(t, err)
	require.True(t, written)

	due, err = CollectionMemberDue(ctx, collection, []string{actor}, 1<<40, 10)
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

// TestCollectionMember_TakeIgnoresALiveLeaseButNotDueness checks that a Member task can take a row Index leased
// for it, and still cannot take one that is gone or not due
func TestCollectionMember_TakeIgnoresALiveLeaseButNotDueness(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("CollectionMember")
	ctx := context.Background()
	const actor = "https://remote.example/users/a"

	require.NoError(t, CollectionMemberEnsure(ctx, collection, actor, 100))

	taken, err := CollectionMemberTake(ctx, collection, actor, 99, 900)
	require.NoError(t, err)
	require.False(t, taken, "not due yet")

	// Index leased the row to 1000; a task running at 1500 (after that lease) or at 200 (before it) takes it
	claimed, err := CollectionMemberClaim(ctx, collection, actor, 100, 1000)
	require.NoError(t, err)
	require.True(t, claimed)

	taken, err = CollectionMemberTake(ctx, collection, actor, 200, 1100)
	require.NoError(t, err)
	require.True(t, taken, "a live lease does not stop the task Index queued")

	written, err := CollectionMemberFinish(ctx, collection, actor, 1100, bson.M{"nextFetch": 5000}, nil)
	require.NoError(t, err)
	require.True(t, written)

	taken, err = CollectionMemberTake(ctx, collection, actor, 200, 1300)
	require.NoError(t, err)
	require.False(t, taken, "read since, so not due")

	written, err = CollectionMemberFinish(ctx, collection, actor, 0, bson.M{"status": model.CollectionMemberStatusGone, "nextFetch": 0}, nil)
	require.NoError(t, err)
	require.False(t, written, "no lease is held, so nothing is written")

	_, err = database.Collection("CollectionMember").UpdateOne(ctx, bson.M{"actorId": actor}, bson.M{"$set": bson.M{"status": model.CollectionMemberStatusGone, "nextFetch": 0}})
	require.NoError(t, err)

	taken, err = CollectionMemberTake(ctx, collection, actor, 9000, 9900)
	require.NoError(t, err)
	require.False(t, taken, "a gone account is never taken")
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
	due, err := CollectionMemberDue(ctx, collection, ids, 10000, 3)
	require.NoError(t, err)
	require.Len(t, due, 9, "three chunks, three rows each")

	known, err := CollectionMemberKnown(ctx, collection, ids)
	require.NoError(t, err)
	require.Len(t, known, 2500)
}
