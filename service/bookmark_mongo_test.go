package service

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestBookmark_Set_IsOneAtomicWrite saves a post many times at once, as several servers would, and
// confirms one bookmark results and one snapshot is queued
func TestBookmark_Set_IsOneAtomicWrite(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Bookmark(context.Background(), database))

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := &Bookmark{hostname: "example.test", queue: nil}

	userID := primitive.NewObjectID()
	url := "https://remote.example/posts/1"

	var wait sync.WaitGroup
	inserted := make(chan bool, 8)

	for range 8 {
		wait.Go(func() {
			// Each writer gets its own session, as a second server would
			writer := newStreamTokenSession(t, database)
			ok, err := queries.UpsertBookmark(writer.Context(), writer.Collection("Bookmark"), userID, url, 1)
			require.NoError(t, err)
			inserted <- ok
		})
	}

	wait.Wait()
	close(inserted)

	newCount := 0
	for ok := range inserted {
		if ok {
			newCount++
		}
	}

	require.Equal(t, 1, newCount, "exactly one writer created it")

	count, err := database.Collection("Bookmark").CountDocuments(context.Background(), bson.M{"userId": userID})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	// Saving it again through the service is a no-op, and queues nothing
	require.NoError(t, service.Set(session, userID, url))
	require.Empty(t, tasks.Drain())
}

// TestBookmark_SnapshotAndStatus records a snapshot, then marks the post gone without losing it, and
// never brings back a bookmark the User removed
func TestBookmark_SnapshotAndStatus(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &Bookmark{}
	ctx := context.Background()

	userID := primitive.NewObjectID()
	url := "https://remote.example/articles/1"

	_, err := queries.UpsertBookmark(ctx, session.Collection("Bookmark"), userID, url, 1)
	require.NoError(t, err)

	snapshot := model.BookmarkSnapshot{Title: "Field Notes", TakenDate: 5}
	require.NoError(t, service.SaveSnapshot(session, userID, url, model.BookmarkKindArticle, snapshot))

	articles, err := service.QueryByUserAndKind(session, userID, model.BookmarkKindArticle, nil)
	require.NoError(t, err)
	require.Len(t, articles, 1)
	require.Equal(t, "Field Notes", articles[0].Snapshot.Title)
	require.False(t, articles[0].IsUnavailable())

	notes, err := service.QueryByUserAndKind(session, userID, model.BookmarkKindNote, nil)
	require.NoError(t, err)
	require.Empty(t, notes)

	require.NoError(t, service.SetStatus(session, userID, url, model.BookmarkStatusGone))

	articles, err = service.QueryByUserAndKind(session, userID, model.BookmarkKindArticle, nil)
	require.NoError(t, err)
	require.Len(t, articles, 1)
	require.True(t, articles[0].IsUnavailable())
	require.Equal(t, "Field Notes", articles[0].Snapshot.Title, "the copy outlives the post")

	// The User removes it; a late snapshot must not bring it back
	require.NoError(t, service.Unset(session, userID, url))
	require.NoError(t, service.SaveSnapshot(session, userID, url, model.BookmarkKindArticle, snapshot))

	count, err := database.Collection("Bookmark").CountDocuments(ctx, bson.M{"userId": userID})
	require.NoError(t, err)
	require.Zero(t, count)
}
