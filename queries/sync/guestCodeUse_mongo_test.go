package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// Used-code records must expire on their own, or the collection grows without bound
func TestGuestCodeUse_BuildsTheExpiryIndex(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, GuestCodeUse(ctx, database))

	cursor, err := database.Collection("GuestCodeUse").Indexes().List(ctx)
	require.NoError(t, err)

	var indexes []bson.M
	require.NoError(t, cursor.All(ctx, &indexes))

	found := false

	for _, index := range indexes {
		if index["name"] == "idx_GuestCodeUse_Expire" {
			found = true
			require.EqualValues(t, 0, index["expireAfterSeconds"])
		}
	}

	require.True(t, found)

	// Running it again is harmless
	require.NoError(t, GuestCodeUse(ctx, database))
}
