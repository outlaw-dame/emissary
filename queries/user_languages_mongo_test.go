package queries

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against the local replica set and skip without it.

// TestUserSetLanguagesDefault_WritesOnce is sixteen servers deriving a User's default languages at once: one
// writes, and none overwrites it, nor a User's own choice
func TestUserSetLanguagesDefault_WritesOnce(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewSession(database).Collection("User")

	userID := primitive.NewObjectID()
	_, err := database.Collection("User").InsertOne(ctx, bson.M{"_id": userID, "deleteDate": 0})
	require.NoError(t, err)

	var wait sync.WaitGroup
	var wrote atomic.Int32

	for index := range 16 {
		wait.Go(func() {
			languages := []string{"pt"}
			if index%2 == 1 {
				languages = []string{"en"}
			}
			ok, err := UserSetLanguagesDefault(ctx, collection, userID, languages)
			require.NoError(t, err)
			if ok {
				wrote.Add(1)
			}
		})
	}

	wait.Wait()
	require.Equal(t, int32(1), wrote.Load())

	// A User who chose languages keeps them, and gets no default
	chosenID := primitive.NewObjectID()
	_, err = database.Collection("User").InsertOne(ctx, bson.M{"_id": chosenID, "deleteDate": 0, "languages": bson.A{"cy"}})
	require.NoError(t, err)

	ok, err := UserSetLanguagesDefault(ctx, collection, chosenID, []string{"en"})
	require.NoError(t, err)
	require.False(t, ok)

	// An empty list writes nothing
	ok, err = UserSetLanguagesDefault(ctx, collection, primitive.NewObjectID(), nil)
	require.NoError(t, err)
	require.False(t, ok)
}
