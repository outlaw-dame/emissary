package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// The For You, Subscriptions and home timelines page by (userId, rank), so the NewsFeed index set must keep
// idx_NewsFeed_User_Rank, with rank descending and rows that were deleted left out.
func TestNewsFeed_HasTheUserRankIndex(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, NewsFeed(ctx, database))

	cursor, err := database.Collection("NewsFeed").Indexes().List(ctx)
	require.NoError(t, err)

	var indexes []bson.M
	require.NoError(t, cursor.All(ctx, &indexes))

	for _, index := range indexes {

		if index["name"] != "idx_NewsFeed_User_Rank" {
			continue
		}

		keys, ok := index["key"].(bson.M)
		require.True(t, ok)
		require.Len(t, keys, 2)
		require.EqualValues(t, 1, keys["userId"])
		require.EqualValues(t, -1, keys["rank"])

		partial, ok := index["partialFilterExpression"].(bson.M)
		require.True(t, ok, "the index is partial")
		require.EqualValues(t, 0, partial["deleteDate"])

		// Running the sync again leaves it alone
		require.NoError(t, NewsFeed(ctx, database))
		return
	}

	require.Fail(t, "idx_NewsFeed_User_Rank is not in the NewsFeed index set")
}
