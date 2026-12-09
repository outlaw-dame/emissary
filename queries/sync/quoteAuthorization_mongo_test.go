package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// TestQuoteAuthorization_BuildsTheUnfinishedIndex lists the indexes instead of trusting the returned error,
// because the indexer reports a create failure and carries on.  MongoDB refuses a partial filter on an
// index that is only on _id, so this fails if the index is declared that way.
func TestQuoteAuthorization_BuildsTheUnfinishedIndex(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, QuoteAuthorization(ctx, database))

	cursor, err := database.Collection("QuoteAuthorization").Indexes().List(ctx)
	require.NoError(t, err)

	var indexes []bson.M
	require.NoError(t, cursor.All(ctx, &indexes))

	var found bson.M

	for _, index := range indexes {
		if index["name"] == "idx_QuoteAuthorization_Unfinished" {
			found = index
		}
	}

	require.NotNil(t, found, "the unfinished index was not built")
	require.Equal(t, bson.M{"finished": false}, found["partialFilterExpression"])

	keys, ok := found["key"].(bson.M)
	require.True(t, ok)
	require.EqualValues(t, 1, keys["finished"])
	require.EqualValues(t, -1, keys["_id"])
}
