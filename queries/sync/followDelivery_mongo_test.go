package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// TestFollowDelivery_BuildsTheExpiryIndex makes sure the collection that holds delivery records expires them on
// its own, so a record per Following ever made does not pile up
func TestFollowDelivery_BuildsTheExpiryIndex(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, FollowDelivery(ctx, database))

	cursor, err := database.Collection("FollowDelivery").Indexes().List(ctx)
	require.NoError(t, err)

	var indexes []bson.M
	require.NoError(t, cursor.All(ctx, &indexes))

	found := false

	for _, index := range indexes {
		if index["name"] == "idx_FollowDelivery_Expire" {
			found = true
			require.EqualValues(t, 0, index["expireAfterSeconds"])
		}
	}

	require.True(t, found, "the expiry index was not built")
}
