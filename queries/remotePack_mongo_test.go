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

// These tests run against the local replica set and skip without it.

func newTestRemotePack(fetchedDate int64, name string) model.RemotePack {
	pack := model.NewRemotePack()
	pack.SourceURL = "https://fedidevs.com/s/MTExNQ/"
	pack.Source = model.DiscoverySourceFediDevs
	pack.Name = name
	pack.Members = []string{"@aeva@mastodon.gamedev.place"}
	pack.Rank = 1
	pack.FetchedDate = fetchedDate
	return pack
}

// TestUpsertRemotePack_ConcurrentReadsMakeOnePack is sixteen servers storing the same pack at once, then an
// older read arriving late
func TestUpsertRemotePack_ConcurrentReadsMakeOnePack(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.RemotePack(ctx, database))

	collection := mongodb.NewSession(database).Collection("RemotePack")

	var wait sync.WaitGroup

	for range 16 {
		wait.Go(func() {
			pack := newTestRemotePack(2000, "newer")
			require.NoError(t, UpsertRemotePack(ctx, collection, &pack, 1))
		})
	}

	wait.Wait()

	count, err := database.Collection("RemotePack").CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	// An older read never overwrites a newer one
	stale := newTestRemotePack(1000, "older")
	require.NoError(t, UpsertRemotePack(ctx, collection, &stale, 2))

	stored := bson.M{}
	require.NoError(t, database.Collection("RemotePack").FindOne(ctx, bson.M{}).Decode(&stored))
	require.Equal(t, "newer", stored["name"])

	count, err = database.Collection("RemotePack").CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	// A pack not listed since the cutoff is purged
	require.NoError(t, PurgeRemotePacks(ctx, collection, model.DiscoverySourceFediDevs, 3000))

	count, err = database.Collection("RemotePack").CountDocuments(ctx, bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(0), count)
}
