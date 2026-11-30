package upgrades

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestVersion38_BackfillsPrivilegePeriods runs the migration twice against a real MongoDB: an
// active purchase gets one open period, a lapsed one a closed period, and a hand-granted Circle
// membership (no purchase) gets none
func TestVersion38_BackfillsPrivilegePeriods(t *testing.T) {

	database := newUpgradeTestDatabase(t)
	ctx := context.Background()
	privileges := database.Collection("Privilege")
	periods := database.Collection("PrivilegePeriod")

	active, lapsed, granted := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()
	circle, product := primitive.NewObjectID(), primitive.NewObjectID()

	_, err := privileges.InsertMany(ctx, []any{
		bson.M{"_id": active, "circleId": circle, "productId": product, "remotePurchaseId": "sub_a", "identifierType": "EMAIL", "identifierValue": "a@example.com", "createDate": int64(1000), "deleteDate": int64(0)},
		bson.M{"_id": lapsed, "circleId": circle, "remotePurchaseId": "sub_b", "identifierType": "EMAIL", "identifierValue": "b@example.com", "createDate": int64(1000), "deleteDate": int64(5000)},
		bson.M{"_id": granted, "circleId": circle, "remotePurchaseId": "", "createDate": int64(1000), "deleteDate": int64(0)},
	})
	require.NoError(t, err)

	for run := 0; run < 2; run++ {
		require.NoError(t, Version38(ctx, database))
	}

	var activePeriods []bson.M
	cursor, err := periods.Find(ctx, bson.M{"privilegeId": active})
	require.NoError(t, err)
	require.NoError(t, cursor.All(ctx, &activePeriods))
	require.Len(t, activePeriods, 1)
	require.Equal(t, int64(0), activePeriods[0]["endDate"])
	require.Equal(t, int64(1000), activePeriods[0]["startDate"])
	require.Len(t, activePeriods[0]["grants"], 2)

	var lapsedPeriods []bson.M
	cursor, err = periods.Find(ctx, bson.M{"privilegeId": lapsed})
	require.NoError(t, err)
	require.NoError(t, cursor.All(ctx, &lapsedPeriods))
	require.Len(t, lapsedPeriods, 1)
	require.Equal(t, int64(5000), lapsedPeriods[0]["endDate"])

	count, err := periods.CountDocuments(ctx, bson.M{"privilegeId": granted})
	require.NoError(t, err)
	require.Zero(t, count)
}
