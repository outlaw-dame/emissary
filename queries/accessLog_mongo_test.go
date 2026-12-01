package queries

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/realtime"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against a real MongoDB (the local replica set), like the NotificationLog's, because the
// AccessLog is ordered by the database alone.  They skip when none is reachable.

// TestAccessLog_ConcurrentAppendsHaveNoGapsOrDuplicates races writers that share nothing but the database:
// they must still produce 1..N, each exactly once, and the log keeps only the newest AccessLogRetain.
func TestAccessLog_ConcurrentAppendsHaveNoGapsOrDuplicates(t *testing.T) {

	database := newWatchTestDatabase(t)
	identityID := primitive.NewObjectID()

	const writers = 16
	const perWriter = 5

	var waitGroup sync.WaitGroup
	sequences := make(chan int64, writers*perWriter)

	for writer := 0; writer < writers; writer++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			session := mongodb.NewSession(database) // each writer has its own session, as each server would
			for count := 0; count < perWriter; count++ {
				sequence, err := AppendAccessLog(context.Background(), session, identityID, int64(count))
				require.NoError(t, err)
				sequences <- sequence
			}
		}()
	}

	waitGroup.Wait()
	close(sequences)

	seen := map[int64]bool{}

	for sequence := range sequences {
		require.False(t, seen[sequence], "sequence %d was given twice", sequence)
		seen[sequence] = true
	}

	for expected := int64(1); expected <= writers*perWriter; expected++ {
		require.True(t, seen[expected], "sequence %d is missing", expected)
	}

	// The page holds the newest AccessLogRetain entries, numbered without gaps
	page, err := LoadAccessLogAfter(context.Background(), mongodb.NewSession(database), identityID, 0, 1000)
	require.NoError(t, err)
	require.Equal(t, int64(writers*perWriter), page.Sequence)
	require.Len(t, page.Entries, AccessLogRetain)
	require.Equal(t, int64(writers*perWriter-AccessLogRetain+1), page.Earliest)

	for index, entry := range page.Entries {
		require.Equal(t, page.Earliest+int64(index), entry.Sequence)
	}
}

// TestAccessLog_PageAfter pins the page a reader at an offset receives, and that an Identity whose access
// never changed reads as an empty log
func TestAccessLog_PageAfter(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	identityID := primitive.NewObjectID()

	empty, err := LoadAccessLogAfter(ctx, session, identityID, 0, 10)
	require.NoError(t, err)
	require.Equal(t, int64(0), empty.Sequence)
	require.Equal(t, int64(0), empty.Earliest)
	require.Empty(t, empty.Entries)

	for count := 1; count <= 5; count++ {
		_, err := AppendAccessLog(ctx, session, identityID, int64(1000+count))
		require.NoError(t, err)
	}

	page, err := LoadAccessLogAfter(ctx, session, identityID, 2, 2)
	require.NoError(t, err)
	require.Equal(t, int64(5), page.Sequence)
	require.Equal(t, int64(1), page.Earliest)
	require.Len(t, page.Entries, 2)
	require.Equal(t, int64(3), page.Entries[0].Sequence)
	require.Equal(t, int64(1003), page.Entries[0].CreateDate)
	require.Equal(t, int64(4), page.Entries[1].Sequence)

	// A limit of 0 returns the counters alone
	counters, err := LoadAccessLogAfter(ctx, session, identityID, 0, 0)
	require.NoError(t, err)
	require.Equal(t, int64(5), counters.Sequence)
	require.Empty(t, counters.Entries)

	// Deleting the log starts the next one from 1
	require.NoError(t, DeleteAccessLog(ctx, session, identityID))

	sequence, err := AppendAccessLog(ctx, session, identityID, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), sequence)
}

// TestWatchAccessLog_WakesOnEveryAppend pins that every server's watcher wakes its readers on an append,
// addressed by the Identity, for the insert that creates the log and for each update after it
func TestWatchAccessLog_WakesOnEveryAppend(t *testing.T) {

	database := newWatchTestDatabase(t)
	session := mongodb.NewSession(database)
	identityID := primitive.NewObjectID()

	messages := startMessageWatcher(t, database, WatchAccessLog)

	first := awaitMessage(t, messages, func() {
		_, err := AppendAccessLog(context.Background(), session, identityID, 1)
		require.NoError(t, err)
	})

	require.Equal(t, realtime.NewMessage_AccessLog(identityID), first)

	for len(messages) > 0 {
		<-messages
	}

	_, err := AppendAccessLog(context.Background(), session, identityID, 2)
	require.NoError(t, err)

	require.Equal(t, realtime.NewMessage_AccessLog(identityID), nextMessage(t, messages))
}
