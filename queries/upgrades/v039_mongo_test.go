package upgrades

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestVersion39_AddsRecommendChannel runs the migration twice: a User with channels gains RECOMMEND
// once, a User who turned everything off keeps an empty list, and a User with no list is untouched
func TestVersion39_AddsRecommendChannel(t *testing.T) {

	database := newUpgradeTestDatabase(t)
	ctx := context.Background()
	users := database.Collection("User")

	chose, off, none := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	_, err := users.InsertMany(ctx, []any{
		bson.M{"_id": chose, "notificationChannels": bson.A{"REPLY", "FOLLOW"}},
		bson.M{"_id": off, "notificationChannels": bson.A{}},
		bson.M{"_id": none},
	})
	require.NoError(t, err)

	for run := 0; run < 2; run++ {
		require.NoError(t, Version39(ctx, database))
	}

	read := func(id primitive.ObjectID) bson.M {
		var result bson.M
		require.NoError(t, users.FindOne(ctx, bson.M{"_id": id}).Decode(&result))
		return result
	}

	require.Equal(t, bson.A{"REPLY", "FOLLOW", "RECOMMEND"}, read(chose)["notificationChannels"])
	require.Equal(t, bson.A{}, read(off)["notificationChannels"])
	require.NotContains(t, read(none), "notificationChannels")
}
