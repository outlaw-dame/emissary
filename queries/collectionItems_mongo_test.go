package queries

import (
	"context"
	"sync"
	"testing"

	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/event"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// newsRow is a NewsFeed row with only the fields the reader's post checks look at
func newsRow(url string, origin string, deleteDate int64, extra bson.M) bson.M {

	row := bson.M{"_id": primitive.NewObjectID(), "userId": primitive.NewObjectID(), "url": url, "origin": bson.M{"type": origin}, "deleteDate": deleteDate}

	for key, value := range extra {
		row[key] = value
	}

	return row
}

// TestNewsFeedHasCollectionItems says yes only for a live item a saved Collection brought
func TestNewsFeedHasCollectionItems(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.NewsFeed(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("NewsFeed")
	ctx := context.Background()

	has, err := NewsFeedHasCollectionItems(ctx, collection)
	require.NoError(t, err)
	require.False(t, has, "an empty feed")

	_, err = database.Collection("NewsFeed").InsertMany(ctx, []any{
		newsRow("https://a.example/1", "TAG", 0, nil),
		newsRow("https://a.example/2", "FOLLOWING", 0, nil),
		newsRow("https://a.example/3", "COLLECTION", 5, nil),
	})
	require.NoError(t, err)

	has, err = NewsFeedHasCollectionItems(ctx, collection)
	require.NoError(t, err)
	require.False(t, has, "other origins and deleted items do not count")

	_, err = database.Collection("NewsFeed").InsertOne(ctx, newsRow("https://a.example/4", "COLLECTION", 0, nil))
	require.NoError(t, err)

	has, err = NewsFeedHasCollectionItems(ctx, collection)
	require.NoError(t, err)
	require.True(t, has)
}

// TestNewsFeedHasCollectionItems_ReadsNothingWhenThereAreNone proves the idle check does not scan the feed.  Without
// the hint, MongoDB plans a collection scan for this filter whenever nothing matches (the index keys are not in the
// filter), so a server with no Collection posts would read every NewsFeed row each cycle.
func TestNewsFeedHasCollectionItems_ReadsNothingWhenThereAreNone(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.NewsFeed(ctx, database))

	rows := make([]any, 0, 2000)
	for range 2000 {
		rows = append(rows, newsRow("https://a.example/"+primitive.NewObjectID().Hex(), "FOLLOWING", 0, nil))
	}
	_, err := database.Collection("NewsFeed").InsertMany(ctx, rows)
	require.NoError(t, err)

	// Record every find the check sends, using a second connection that carries a monitor
	var mutex sync.Mutex
	var finds []bson.Raw

	monitor := &event.CommandMonitor{
		Started: func(_ context.Context, started *event.CommandStartedEvent) {
			if started.CommandName == "find" {
				mutex.Lock()
				finds = append(finds, started.Command)
				mutex.Unlock()
			}
		},
	}

	client, err := mongo.Connect(ctx, options.Client().ApplyURI(watchTestConnection).SetMonitor(monitor))
	require.NoError(t, err)
	t.Cleanup(func() { _ = client.Disconnect(context.Background()) })

	collection := mongodb.NewSession(client.Database(database.Name())).Collection("NewsFeed")

	has, err := NewsFeedHasCollectionItems(ctx, collection)
	require.NoError(t, err)
	require.False(t, has)

	mutex.Lock()
	require.Len(t, finds, 1)
	require.Equal(t, newsFeedCollectionIndex, finds[0].Lookup("hint").StringValue(), "the check must name the index")
	mutex.Unlock()

	// The same query, explained: it is served from the index and looks at no documents
	var explained bson.M
	err = database.RunCommand(ctx, bson.D{
		{Key: "explain", Value: bson.D{
			{Key: "find", Value: "NewsFeed"},
			{Key: "filter", Value: newsFeedCollectionFilter},
			{Key: "limit", Value: 1},
			{Key: "hint", Value: newsFeedCollectionIndex},
		}},
		{Key: "verbosity", Value: "executionStats"},
	}).Decode(&explained)
	require.NoError(t, err)

	stats, ok := explained["executionStats"].(bson.M)
	require.True(t, ok)
	require.EqualValues(t, 0, stats["totalDocsExamined"], "no document may be examined")
	require.EqualValues(t, 0, stats["totalKeysExamined"])
}

// TestNewsFeedHasCollectionItems_WorksBeforeTheIndexExists keeps the answer right on a server whose indexes are not
// built yet, where the hint would otherwise make the read fail
func TestNewsFeedHasCollectionItems_WorksBeforeTheIndexExists(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewSession(database).Collection("NewsFeed")

	_, err := database.Collection("NewsFeed").InsertOne(ctx, newsRow("https://a.example/1", "FOLLOWING", 0, nil))
	require.NoError(t, err)

	has, err := NewsFeedHasCollectionItems(ctx, collection)
	require.NoError(t, err)
	require.False(t, has)

	_, err = database.Collection("NewsFeed").InsertOne(ctx, newsRow("https://a.example/2", "COLLECTION", 0, nil))
	require.NoError(t, err)

	has, err = NewsFeedHasCollectionItems(ctx, collection)
	require.NoError(t, err)
	require.True(t, has)
}

// TestNewsFeedCollectionChecks walks the posts a Collection brought, least recently checked first, marks them
// checked on every copy, and deletes a withdrawn post's copies without touching anyone else's
func TestNewsFeedCollectionChecks(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.NewsFeed(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("NewsFeed")
	ctx := context.Background()

	const (
		fresh   = "https://a.example/never-checked"
		stale   = "https://a.example/checked-long-ago"
		recent  = "https://a.example/checked-lately"
		follows = "https://a.example/by-a-following"
	)

	_, err := database.Collection("NewsFeed").InsertMany(ctx, []any{
		newsRow(fresh, "COLLECTION", 0, nil),
		newsRow(fresh, "COLLECTION", 0, nil),
		newsRow(stale, "COLLECTION", 0, bson.M{"collectionCheckDate": 100}),
		newsRow(recent, "COLLECTION", 0, bson.M{"collectionCheckDate": 9000}),
		newsRow(follows, "FOLLOWING", 0, nil),
		newsRow("https://a.example/deleted", "COLLECTION", 7, nil),
	})
	require.NoError(t, err)

	// Never checked comes first, then the longest ago; one checked since the cutoff is left alone
	url, err := NewsFeedNextCollectionCheck(ctx, collection, 5000, nil)
	require.NoError(t, err)
	require.Equal(t, fresh, url)

	require.NoError(t, NewsFeedMarkCollectionChecked(ctx, collection, fresh, 8000))

	url, err = NewsFeedNextCollectionCheck(ctx, collection, 5000, nil)
	require.NoError(t, err)
	require.Equal(t, stale, url, "both copies of the first post were marked")

	require.NoError(t, NewsFeedMarkCollectionChecked(ctx, collection, stale, 8000))

	url, err = NewsFeedNextCollectionCheck(ctx, collection, 5000, nil)
	require.NoError(t, err)
	require.Empty(t, url, "everything a Collection brought has been checked since the cutoff")

	// A later cutoff brings the longest-ago checks back round first, and not the one checked last
	url, err = NewsFeedNextCollectionCheck(ctx, collection, 8500, nil)
	require.NoError(t, err)
	require.Contains(t, []string{fresh, stale}, url)

	// A withdrawn post goes from every copy, and only a Collection's copies
	removed, err := NewsFeedDeleteCollectionPost(ctx, collection, fresh, 1234)
	require.NoError(t, err)
	require.EqualValues(t, 2, removed)

	removed, err = NewsFeedDeleteCollectionPost(ctx, collection, follows, 1234)
	require.NoError(t, err)
	require.Zero(t, removed, "an item a Following delivered is not a Collection's to remove")

	live, err := database.Collection("NewsFeed").CountDocuments(ctx, bson.M{"url": fresh, "deleteDate": 0})
	require.NoError(t, err)
	require.Zero(t, live)

	live, err = database.Collection("NewsFeed").CountDocuments(ctx, bson.M{"deleteDate": 0})
	require.NoError(t, err)
	require.EqualValues(t, 3, live, "the other posts stay")

	// Nothing is done without an address
	removed, err = NewsFeedDeleteCollectionPost(ctx, collection, "", 1234)
	require.NoError(t, err)
	require.Zero(t, removed)
	require.NoError(t, NewsFeedMarkCollectionChecked(ctx, collection, "", 1))
}

// TestNewsFeedNextCollectionCheckSkipsHosts leaves out the hosts it is told to, matching the whole host (not a
// longer name that starts with it), without regard to case, and through credentials in the address
func TestNewsFeedNextCollectionCheckSkipsHosts(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.NewsFeed(context.Background(), database))
	collection := mongodb.NewSession(database).Collection("NewsFeed")
	ctx := context.Background()

	_, err := database.Collection("NewsFeed").InsertMany(ctx, []any{
		newsRow("https://a.example/1", "COLLECTION", 0, bson.M{"collectionCheckDate": 1}),
		newsRow("https://A.example:8443/2", "COLLECTION", 0, bson.M{"collectionCheckDate": 2}),
		newsRow("https://me@a.example/3", "COLLECTION", 0, bson.M{"collectionCheckDate": 3}),
		newsRow("https://a.example.evil.test/4", "COLLECTION", 0, bson.M{"collectionCheckDate": 4}),
		newsRow("https://b.example/5", "COLLECTION", 0, bson.M{"collectionCheckDate": 5}),
	})
	require.NoError(t, err)

	url, err := NewsFeedNextCollectionCheck(ctx, collection, 100, []string{"a.example"})
	require.NoError(t, err)
	require.Equal(t, "https://A.example:8443/2", url, "a different port is a different host")

	url, err = NewsFeedNextCollectionCheck(ctx, collection, 100, []string{"a.example", "a.example:8443"})
	require.NoError(t, err)
	require.Equal(t, "https://a.example.evil.test/4", url, "credentials do not hide a skipped host, and a longer name is not the same host")

	url, err = NewsFeedNextCollectionCheck(ctx, collection, 100, []string{"A.EXAMPLE", "a.example:8443", "a.example.evil.test", "b.example"})
	require.NoError(t, err)
	require.Empty(t, url)
}
