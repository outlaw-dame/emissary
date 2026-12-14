package upgrades

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

func TestVersion43_RegistrationReceiptTTL(t *testing.T) {
	database := newUpgradeTestDatabase(t)
	ctx := context.Background()
	for range 2 {
		require.NoError(t, Version43(ctx, database))
	}
	cursor, err := database.Collection("RegistrationConfirmation").Indexes().List(ctx)
	require.NoError(t, err)
	var indexes []bson.M
	require.NoError(t, cursor.All(ctx, &indexes))
	found := false
	for _, index := range indexes {
		if index["name"] == "idx_RegistrationConfirmation_Expiry" {
			found = true
			require.Contains(t, index, "expireAfterSeconds")
			require.EqualValues(t, 0, index["expireAfterSeconds"])
		}
	}
	require.True(t, found, "registration receipt TTL index missing")
}
