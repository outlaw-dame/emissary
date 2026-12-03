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

// TestUserSetReadingPreferences_WritesOnlyItsFields changes the chosen languages and regions and nothing else,
// so a profile edit saved at the same moment on another server keeps its fields, and a list not sent is left
// alone
func TestUserSetReadingPreferences_WritesOnlyItsFields(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewSession(database).Collection("User")

	userID := primitive.NewObjectID()
	_, err := database.Collection("User").InsertOne(ctx, bson.M{"_id": userID, "deleteDate": 0, "displayName": "Ana", "regions": bson.A{"eu"}})
	require.NoError(t, err)

	require.NoError(t, UserSetReadingPreferences(ctx, collection, userID, []string{"pt", "en"}, nil))

	stored := bson.M{}
	require.NoError(t, database.Collection("User").FindOne(ctx, bson.M{"_id": userID}).Decode(&stored))
	require.Equal(t, "Ana", stored["displayName"])
	require.Equal(t, bson.A{"pt", "en"}, stored["languages"])
	require.Equal(t, bson.A{"eu"}, stored["regions"], "a list not sent is left alone")

	// An empty list removes the field, as a whole-document save of an empty list would
	require.NoError(t, UserSetReadingPreferences(ctx, collection, userID, []string{}, []string{}))

	stored = bson.M{}
	require.NoError(t, database.Collection("User").FindOne(ctx, bson.M{"_id": userID}).Decode(&stored))
	require.NotContains(t, stored, "languages")
	require.NotContains(t, stored, "regions")
	require.Equal(t, "Ana", stored["displayName"])
}
