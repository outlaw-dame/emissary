package queries

import (
	"context"
	"testing"

	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestRawUpdateCount_CountsOnlyRecordsItChanged pins that a record which already holds the new value matches the
// criteria but is not counted, so a caller can tell a real change from a no-op
func TestRawUpdateCount_CountsOnlyRecordsItChanged(t *testing.T) {

	database := newWatchTestDatabase(t)
	session := mongodb.NewSession(database)
	ctx := context.Background()
	group := primitive.NewObjectID()

	for _, state := range []string{"old", "old", "new"} {
		_, err := database.Collection("RawUpdateCountTest").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "group": group, "state": state})
		require.NoError(t, err)
	}

	collection := session.Collection("RawUpdateCountTest")
	criteria := exp.Equal("group", group)
	update := bson.M{"$set": bson.M{"state": "new"}}

	changed, err := RawUpdateCount(ctx, collection, criteria, update)
	require.NoError(t, err)
	require.Equal(t, int64(2), changed, "the record that was already new is not counted")

	changed, err = RawUpdateCount(ctx, collection, criteria, update)
	require.NoError(t, err)
	require.Zero(t, changed, "a repeat changes nothing")

	require.NoError(t, RawUpdate(ctx, collection, criteria, bson.M{"$set": bson.M{"state": "newer"}}), "RawUpdate shares the implementation")

	changed, err = RawUpdateCount(ctx, collection, exp.Equal("group", primitive.NewObjectID()), update)
	require.NoError(t, err)
	require.Zero(t, changed, "nothing matched")
}
