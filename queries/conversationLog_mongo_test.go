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
// ConversationLog is ordered by the database alone.  They skip when none is reachable.

// TestConversationLog_ConcurrentAppendsHaveNoGapsOrDuplicates races writers that share nothing but the database:
// they must still produce 1..N, each exactly once, and the log keeps only the newest ConversationLogRetain.
func TestConversationLog_ConcurrentAppendsHaveNoGapsOrDuplicates(t *testing.T) {

	database := newWatchTestDatabase(t)
	userID := primitive.NewObjectID()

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
				sequence, err := AppendConversationLog(context.Background(), session, userID, int64(count))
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

	// The page holds the newest ConversationLogRetain entries, numbered without gaps
	page, err := LoadConversationLogAfter(context.Background(), mongodb.NewSession(database), userID, 0, 1000)
	require.NoError(t, err)
	require.Equal(t, int64(writers*perWriter), page.Sequence)
	require.Len(t, page.Entries, ConversationLogRetain)
	require.Equal(t, int64(writers*perWriter-ConversationLogRetain+1), page.Earliest)

	for index, entry := range page.Entries {
		require.Equal(t, page.Earliest+int64(index), entry.Sequence)
	}
}

// TestConversationLog_PageAfter pins the page a reader at an offset receives, and that a User whose conversations
// never changed reads as an empty log
func TestConversationLog_PageAfter(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	userID := primitive.NewObjectID()

	empty, err := LoadConversationLogAfter(ctx, session, userID, 0, 10)
	require.NoError(t, err)
	require.Equal(t, int64(0), empty.Sequence)
	require.Equal(t, int64(0), empty.Earliest)
	require.Empty(t, empty.Entries)

	for count := 1; count <= 5; count++ {
		_, err := AppendConversationLog(ctx, session, userID, int64(1000+count))
		require.NoError(t, err)
	}

	page, err := LoadConversationLogAfter(ctx, session, userID, 2, 2)
	require.NoError(t, err)
	require.Equal(t, int64(5), page.Sequence)
	require.Equal(t, int64(1), page.Earliest)
	require.Len(t, page.Entries, 2)
	require.Equal(t, int64(3), page.Entries[0].Sequence)
	require.Equal(t, int64(1003), page.Entries[0].CreateDate)
	require.Equal(t, int64(4), page.Entries[1].Sequence)

	// A limit of 0 returns the counters alone
	counters, err := LoadConversationLogAfter(ctx, session, userID, 0, 0)
	require.NoError(t, err)
	require.Equal(t, int64(5), counters.Sequence)
	require.Empty(t, counters.Entries)

	// Deleting the log starts the next one from 1
	require.NoError(t, DeleteConversationLog(ctx, session, userID))

	sequence, err := AppendConversationLog(ctx, session, userID, 1)
	require.NoError(t, err)
	require.Equal(t, int64(1), sequence)
}

// TestWatchConversationLog_WakesOnEveryAppend pins that every server's watcher wakes its readers on an append,
// addressed by the User, for the insert that creates the log and for each update after it
func TestWatchConversationLog_WakesOnEveryAppend(t *testing.T) {

	database := newWatchTestDatabase(t)
	session := mongodb.NewSession(database)
	userID := primitive.NewObjectID()

	messages := startMessageWatcher(t, database, WatchConversationLog)

	first := awaitMessage(t, messages, func() {
		_, err := AppendConversationLog(context.Background(), session, userID, 1)
		require.NoError(t, err)
	})

	require.Equal(t, realtime.NewMessage_ConversationLog(userID), first)

	for len(messages) > 0 {
		<-messages
	}

	_, err := AppendConversationLog(context.Background(), session, userID, 2)
	require.NoError(t, err)

	require.Equal(t, realtime.NewMessage_ConversationLog(userID), nextMessage(t, messages))
}

// TestConversationLog_UsersDoNotShareALog pins that each User has a log of their own: appending for one never
// shows in another's page, never moves another's counter, and deleting one leaves the other alone
func TestConversationLog_UsersDoNotShareALog(t *testing.T) {

	session := mongodb.NewSession(newWatchTestDatabase(t))
	ctx := context.Background()
	alice, bob := primitive.NewObjectID(), primitive.NewObjectID()

	for count := 0; count < 3; count++ {
		_, err := AppendConversationLog(ctx, session, alice, int64(100+count))
		require.NoError(t, err)
	}

	sequence, err := AppendConversationLog(ctx, session, bob, 900)
	require.NoError(t, err)
	require.Equal(t, int64(1), sequence, "Bob's log starts from 1 whatever Alice's holds")

	alicePage, err := LoadConversationLogAfter(ctx, session, alice, 0, 10)
	require.NoError(t, err)
	require.Equal(t, int64(3), alicePage.Sequence)
	require.Len(t, alicePage.Entries, 3)

	for _, entry := range alicePage.Entries {
		require.NotEqual(t, int64(900), entry.CreateDate, "Bob's entry must not appear in Alice's page")
	}

	require.NoError(t, DeleteConversationLog(ctx, session, bob))

	alicePage, err = LoadConversationLogAfter(ctx, session, alice, 0, 10)
	require.NoError(t, err)
	require.Equal(t, int64(3), alicePage.Sequence, "deleting Bob's log leaves Alice's alone")

	bobPage, err := LoadConversationLogAfter(ctx, session, bob, 0, 10)
	require.NoError(t, err)
	require.Zero(t, bobPage.Sequence)
}

// TestWatchConversationLog_WakesOnlyTheOwner pins that an append wakes the readers of that User and nobody else
func TestWatchConversationLog_WakesOnlyTheOwner(t *testing.T) {

	database := newWatchTestDatabase(t)
	session := mongodb.NewSession(database)
	alice, bob := primitive.NewObjectID(), primitive.NewObjectID()

	messages := startMessageWatcher(t, database, WatchConversationLog)

	awaitMessage(t, messages, func() {
		_, err := AppendConversationLog(context.Background(), session, alice, 1)
		require.NoError(t, err)
	})

	for len(messages) > 0 {
		<-messages
	}

	_, err := AppendConversationLog(context.Background(), session, bob, 2)
	require.NoError(t, err)

	message := nextMessage(t, messages)
	require.Equal(t, realtime.NewMessage_ConversationLog(bob), message)
	require.NotEqual(t, alice, message.ObjectID)
}
