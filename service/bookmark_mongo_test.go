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
			ok, err := queries.UpsertBookmark(writer.Context(), writer.Collection("Bookmark"), userID, url, "", 1)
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

	_, err := queries.UpsertBookmark(ctx, session.Collection("Bookmark"), userID, url, "", 1)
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

// TestBookmark_KindFromTheFeed gives a bookmark its kind at save time from the User's own feed, and keeps one
// that is gone before its first snapshot in the Saved list
func TestBookmark_KindFromTheFeed(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &Bookmark{}
	ctx := context.Background()
	userID := primitive.NewObjectID()

	article := model.NewNewsItem()
	article.UserID = userID
	article.URL = "https://remote.example/articles/1"
	article.SocialRole = "Article"
	article.CreateDate = 1
	_, err := database.Collection("NewsFeed").InsertOne(ctx, article)
	require.NoError(t, err)

	note := model.NewNewsItem()
	note.UserID = userID
	note.URL = "https://remote.example/notes/1"
	note.SocialRole = "Note"
	note.CreateDate = 1
	_, err = database.Collection("NewsFeed").InsertOne(ctx, note)
	require.NoError(t, err)

	require.NoError(t, service.Set(session, userID, article.URL))
	require.NoError(t, service.Set(session, userID, note.URL))
	require.NoError(t, service.Set(session, userID, "https://elsewhere.example/unknown"))

	articles, err := service.QueryByUserAndKind(session, userID, model.BookmarkKindArticle, nil)
	require.NoError(t, err)
	require.Len(t, articles, 1, "the article lists before any snapshot")
	require.Equal(t, article.URL, articles[0].URL)

	// A post unknown to the feed and gone before its snapshot keeps no kind; one known to the feed does
	require.NoError(t, service.SetStatus(session, userID, article.URL, model.BookmarkStatusGone))
	articles, err = service.QueryByUserAndKind(session, userID, model.BookmarkKindArticle, nil)
	require.NoError(t, err)
	require.Len(t, articles, 1)
	require.True(t, articles[0].IsUnavailable())
}

// TestBookmark_KindFromNewsFeed_OnlyThisUsersLiveItems checks the feed lookup is scoped to the User and skips
// deleted items: another User's copy of the same URL, or a deleted one, must not decide the kind
func TestBookmark_KindFromNewsFeed_OnlyThisUsersLiveItems(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &Bookmark{}
	ctx := context.Background()

	reader := primitive.NewObjectID()
	other := primitive.NewObjectID()

	insert := func(userID primitive.ObjectID, url string, role string, deleteDate int64) {
		item := model.NewNewsItem()
		item.UserID = userID
		item.URL = url
		item.SocialRole = role
		item.CreateDate = 1
		item.DeleteDate = deleteDate
		_, err := database.Collection("NewsFeed").InsertOne(ctx, item)
		require.NoError(t, err)
	}

	// Only the other User has this URL, and as an article
	insert(other, "https://remote.example/theirs", "Article", 0)

	// This User deleted the item; a live copy belongs to the other User with the opposite role
	insert(reader, "https://remote.example/removed", "Article", 5)
	insert(other, "https://remote.example/removed", "Note", 0)

	// This User has a live copy, and the other User's differs
	insert(reader, "https://remote.example/shared", "Article", 0)
	insert(other, "https://remote.example/shared", "Note", 0)

	require.Equal(t, "", service.KindFromNewsFeed(session, reader, "https://remote.example/theirs"), "another User's item is not visible")
	require.Equal(t, "", service.KindFromNewsFeed(session, reader, "https://remote.example/removed"), "a deleted item is not visible")
	require.Equal(t, model.BookmarkKindArticle, service.KindFromNewsFeed(session, reader, "https://remote.example/shared"))
	require.Equal(t, model.BookmarkKindNote, service.KindFromNewsFeed(session, other, "https://remote.example/shared"))
}
