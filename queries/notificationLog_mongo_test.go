package queries

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against a real MongoDB (the local replica set), because the whole point of the
// NotificationLog is how the database orders concurrent appends.  They skip when none is reachable.

// TestNotificationLog_NumbersAppendsFromOne pins the sequence a single writer produces
func TestNotificationLog_NumbersAppendsFromOne(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	userID := primitive.NewObjectID()

	// A User with no log reads as an empty one
	empty, err := LoadNotificationLog(ctx, session, userID)
	require.NoError(t, err)
	require.Equal(t, int64(0), empty.Sequence)
	require.Empty(t, empty.Entries)

	for expected := int64(1); expected <= 3; expected++ {
		sequence, err := AppendNotificationLog(ctx, session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID(), Type: "REPLY"})
		require.NoError(t, err)
		require.Equal(t, expected, sequence)
	}

	log, err := LoadNotificationLog(ctx, session, userID)
	require.NoError(t, err)
	require.Equal(t, int64(3), log.Sequence)
	require.Len(t, log.Entries, 3)

	for index, entry := range log.Entries {
		require.Equal(t, int64(index+1), entry.Sequence)
		require.Equal(t, "REPLY", entry.Type)
	}
}

// TestNotificationLog_ConcurrentAppendsHaveNoGapsOrDuplicates is the reason the log is one document:
// writers that share nothing but the database must still produce 1..N, each exactly once.
func TestNotificationLog_ConcurrentAppendsHaveNoGapsOrDuplicates(t *testing.T) {

	database := newWatchTestDatabase(t)
	userID := primitive.NewObjectID()

	// Sixteen writers is twice what exhausted the old compare-and-set's retries on a real replica set
	const writers = 16
	const perWriter = 10

	var waitGroup sync.WaitGroup
	errs := make(chan error, writers*perWriter)

	for writer := 0; writer < writers; writer++ {

		waitGroup.Add(1)

		go func() {
			defer waitGroup.Done()

			// Each writer gets its own session, as separate servers would
			session := mongodb.NewSession(database)

			for count := 0; count < perWriter; count++ {
				if _, err := AppendNotificationLog(context.Background(), session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID()}); err != nil {
					errs <- err
				}
			}
		}()
	}

	waitGroup.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	log, err := LoadNotificationLog(context.Background(), mongodb.NewSession(database), userID)
	require.NoError(t, err)
	require.Equal(t, int64(writers*perWriter), log.Sequence)
	require.Len(t, log.Entries, writers*perWriter)

	for index, entry := range log.Entries {
		require.Equal(t, int64(index+1), entry.Sequence, "entries must be numbered 1..N in order")
	}
}

// TestNotificationLog_KeepsTheNewestEntries pins retention: the counter keeps counting while the
// oldest entries fall off, so a reader can tell that what it missed is gone.
func TestNotificationLog_KeepsTheNewestEntries(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	userID := primitive.NewObjectID()

	total := NotificationLogRetain + 5

	for count := 0; count < total; count++ {
		_, err := AppendNotificationLog(ctx, session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID()})
		require.NoError(t, err)
	}

	log, err := LoadNotificationLog(ctx, session, userID)
	require.NoError(t, err)
	require.Equal(t, int64(total), log.Sequence)
	require.Len(t, log.Entries, NotificationLogRetain)
	require.Equal(t, int64(6), log.Entries[0].Sequence)
	require.Equal(t, int64(total), log.Entries[len(log.Entries)-1].Sequence)
}

// TestNotificationLog_Delete pins that a deleted log starts over from 1
func TestNotificationLog_Delete(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	userID := primitive.NewObjectID()

	_, err := AppendNotificationLog(ctx, session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID()})
	require.NoError(t, err)

	require.NoError(t, DeleteNotificationLog(ctx, session, userID))

	sequence, err := AppendNotificationLog(ctx, session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID()})
	require.NoError(t, err)
	require.Equal(t, int64(1), sequence)
}

// TestWatchNotificationLog_WakesOnEveryAppend pins that the watcher sends a wake-up for appends, which
// are $set/$push updates and carry no document: it reads the event's documentKey instead.
func TestWatchNotificationLog_WakesOnEveryAppend(t *testing.T) {

	database := newWatchTestDatabase(t)
	session := mongodb.NewSession(database)
	userID := primitive.NewObjectID()

	messages := startMessageWatcher(t, database, WatchNotificationLog)

	// The first append inserts the log document
	first := awaitMessage(t, messages, func() {
		_, err := AppendNotificationLog(context.Background(), session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID()})
		require.NoError(t, err)
	})

	require.Equal(t, realtime.NewMessage_NotificationLog(userID), first)

	// Drain wake-ups from the retried appends above, then check that an update (not an insert) wakes too
	for len(messages) > 0 {
		<-messages
	}

	_, err := AppendNotificationLog(context.Background(), session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID()})
	require.NoError(t, err)

	require.Equal(t, realtime.NewMessage_NotificationLog(userID), nextMessage(t, messages))
}

// TestDocumentKey pins how a change event's documentKey is read
func TestDocumentKey(t *testing.T) {

	userID := primitive.NewObjectID()

	key, ok := documentKey(mustMarshal(t, bson.M{"operationType": "update", "documentKey": bson.M{"_id": userID}}))
	require.True(t, ok)
	require.Equal(t, userID, key.Lookup("_id").ObjectID())

	_, ok = documentKey(mustMarshal(t, bson.M{"operationType": "update"}))
	require.False(t, ok)

	_, ok = documentKey(bson.Raw{})
	require.False(t, ok)
}

// TestNotificationLog_PageAfter pins the page a reader at an offset receives: only newer entries, capped
// at the limit, with the counter and the oldest retained sequence alongside
func TestNotificationLog_PageAfter(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	userID := primitive.NewObjectID()

	// A User with no log reads as an empty page
	empty, err := LoadNotificationLogAfter(ctx, session, userID, 0, 10)
	require.NoError(t, err)
	require.Equal(t, model.NotificationLogPage{}, empty)

	total := NotificationLogRetain + 5

	for count := 0; count < total; count++ {
		_, err := AppendNotificationLog(ctx, session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID(), Type: "LIKE"})
		require.NoError(t, err)
	}

	t.Run("NewerEntriesOnly", func(t *testing.T) {
		page, err := LoadNotificationLogAfter(ctx, session, userID, int64(total-3), 100)
		require.NoError(t, err)
		require.Equal(t, int64(total), page.Sequence)
		require.Equal(t, int64(6), page.Earliest, "the oldest five fell off")
		require.Len(t, page.Entries, 3)
		require.Equal(t, int64(total-2), page.Entries[0].Sequence)
		require.Equal(t, "LIKE", page.Entries[0].Type)
	})

	t.Run("Limit", func(t *testing.T) {
		page, err := LoadNotificationLogAfter(ctx, session, userID, 0, 4)
		require.NoError(t, err)
		require.Len(t, page.Entries, 4)
		require.Equal(t, int64(6), page.Entries[0].Sequence)
	})

	t.Run("CountersOnly", func(t *testing.T) {
		page, err := LoadNotificationLogAfter(ctx, session, userID, 0, 0)
		require.NoError(t, err)
		require.Empty(t, page.Entries)
		require.Equal(t, int64(total), page.Sequence)
		require.Equal(t, int64(6), page.Earliest)
	})

	t.Run("AtTheTail", func(t *testing.T) {
		page, err := LoadNotificationLogAfter(ctx, session, userID, int64(total), 100)
		require.NoError(t, err)
		require.Empty(t, page.Entries)
		require.Equal(t, int64(total), page.Sequence)
	})
}

// TestNotificationLog_StoresDollarStringsLiterally pins the $literal wrapping in the append pipeline: a value
// that looks like a field path is stored as text, not evaluated against the document
func TestNotificationLog_StoresDollarStringsLiterally(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	userID := primitive.NewObjectID()

	_, err := AppendNotificationLog(ctx, session, userID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID(), Type: "$seq"})
	require.NoError(t, err)

	log, err := LoadNotificationLog(ctx, session, userID)
	require.NoError(t, err)
	require.Len(t, log.Entries, 1)
	require.Equal(t, "$seq", log.Entries[0].Type)
}
