package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/queries"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

/******************************************
 * Retention
 ******************************************/

// TestCollectionLifecycle_RetentionPurgesOldUnansweredCollectionPosts ages out the Collection posts nobody
// answered, keeps the answered and the recent, and does the same for tag posts in the same pass
func TestCollectionLifecycle_RetentionPurgesOldUnansweredCollectionPosts(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()
	now := time.Now()
	old := now.Add(-15 * 24 * time.Hour).UnixMilli()

	// s1's posts are all old, and s1 liked c.  s2's are recent.
	world.update("s1", bson.M{}, bson.M{"$set": bson.M{"createDate": old}})
	world.update("s1", bson.M{"url": world.post("bob", "c")}, bson.M{"$set": bson.M{"response": bson.M{"like": primitive.NewObjectID()}}})

	// A tag's item that is just as old goes in the same pass
	_, err := world.database.Collection("NewsFeed").InsertOne(context.Background(), bson.M{
		"_id": primitive.NewObjectID(), "userId": world.savers["s1"], "url": "https://remote.example/notes/tagged", "origin": bson.M{"type": "TAG"},
		"matchedTags": bson.A{"apple"}, "createDate": old, "deleteDate": 0,
	})
	require.NoError(t, err)

	purged, err := queries.NewsFeedPurgeIndirectItems(session.Context(), session.Collection("NewsFeed"), now.Add(-indirectItemRetention).UnixMilli(), now.UnixMilli())
	require.NoError(t, err)
	require.Equal(t, int64(5), purged, "alice's two and bob's c are not all: a, b, d, e and the tagged item")

	require.Equal(t, []string{world.post("bob", "c")}, world.urls("s1"), "the liked post stays")
	require.Equal(t, world.all(), world.urls("s2"), "recent posts stay, and so does everyone else's feed")
	require.Equal(t, world.all(), world.urls("s3"))

	// A second pass finds nothing
	purged, err = queries.NewsFeedPurgeIndirectItems(session.Context(), session.Collection("NewsFeed"), now.Add(-indirectItemRetention).UnixMilli(), now.UnixMilli())
	require.NoError(t, err)
	require.Zero(t, purged)
}

/******************************************
 * Per-saver cap
 ******************************************/

// TestCollectionReader_StoresOnlyTheNewestPostsPerSaver has an account post eight times in a read, and checks that
// each saver gets the newest MaxSaved of them and no more
func TestCollectionReader_StoresOnlyTheNewestPostsPerSaver(t *testing.T) {

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	alice := fed.actorID("alice")

	harness.settings.MaxSaved = 3
	harness.owner("paper")
	harness.feature("paper", alice)

	for _, name := range []string{"s1", "s2"} {
		harness.saver(name)
		harness.save(name, "paper")
	}

	posts := make([]readerPostSpec, 0, 8)

	for index := range 8 {
		posts = append(posts, readerPostSpec{name: string(rune('a' + index)), age: time.Duration(index+1) * time.Hour})
	}

	harness.publish(fed, "alice", 10, posts...)

	_, reads := harness.runAll()
	require.Len(t, reads, 1)
	require.Equal(t, 8, reads[0].Kept)
	require.Equal(t, 6, reads[0].Saved, "three posts for each of two savers")

	want := []string{alice + "/posts/a", alice + "/posts/b", alice + "/posts/c"}

	for _, name := range []string{"s1", "s2"} {
		require.Equal(t, want, harness.newsURLs(harness.savers[name]), "the three newest")
	}
}
