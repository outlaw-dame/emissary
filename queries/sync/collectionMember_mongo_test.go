package sync

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// TestCollectionMember_OneRowPerActor checks that the index is really built and refuses a second row for
// the same account, since two servers may try to create it at the same moment.
func TestCollectionMember_OneRowPerActor(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, CollectionMember(ctx, database))

	collection := database.Collection("CollectionMember")

	_, err := collection.InsertOne(ctx, bson.M{"actorId": "https://remote.example/@a", "nextFetch": 0})
	require.NoError(t, err)

	_, err = collection.InsertOne(ctx, bson.M{"actorId": "https://remote.example/@a", "nextFetch": 5})
	require.True(t, mongo.IsDuplicateKeyError(err), "a second row for one account must be refused, got %v", err)

	_, err = collection.InsertOne(ctx, bson.M{"actorId": "https://remote.example/@b", "nextFetch": 0})
	require.NoError(t, err)
}
