package queries

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against a real MongoDB (the local replica set), because the edit is one conditional
// update that the mock database cannot run.  They skip when none is reachable.

// TestObjectEditValue_WritesOnlyTheEditedProperties confirms an edit of a direct message changes the
// properties it names, removes the ones it unsets, and leaves everything else as it was, including a
// poll's `closed` written by another server
func TestObjectEditValue_WritesOnlyTheEditedProperties(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewSession(database).Collection("Object")

	userID := primitive.NewObjectID()
	object := model.NewObject()
	object.UserID = userID
	object.Value = mapof.Any{
		"type":      "Question",
		"content":   "<p>old</p>",
		"summary":   "cw",
		"sensitive": true,
		"to":        []any{"https://remote.example/@bob"},
		"closed":    "2026-12-01T00:00:00Z",
	}

	_, err := database.Collection("Object").InsertOne(ctx, object)
	require.NoError(t, err)

	_, matched, err := ObjectEditValue(ctx, collection, userID, object.ObjectID, mapof.Any{"content": "<p>new</p>", "updated": "2026-12-02T00:00:00Z"}, []string{"summary", "sensitive"}, 1000)
	require.NoError(t, err)
	require.True(t, matched)

	var stored bson.M
	require.NoError(t, database.Collection("Object").FindOne(ctx, bson.M{"_id": object.ObjectID}).Decode(&stored))

	value := stored["value"].(bson.M)
	require.Equal(t, "<p>new</p>", value["content"])
	require.Equal(t, "2026-12-02T00:00:00Z", value["updated"])
	require.NotContains(t, value, "summary")
	require.NotContains(t, value, "sensitive")
	require.Equal(t, "2026-12-01T00:00:00Z", value["closed"], "a property the edit does not name survives")
	require.Equal(t, bson.A{"https://remote.example/@bob"}, value["to"], "the audience never changes")
	require.EqualValues(t, 1000, stored["updateDate"])
}

// TestObjectEditValue_OnlyTheAuthorsLiveObject confirms another User's edit, or an edit of a deleted
// message, matches nothing and writes nothing
func TestObjectEditValue_OnlyTheAuthorsLiveObject(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewSession(database).Collection("Object")

	object := model.NewObject()
	object.UserID = primitive.NewObjectID()
	object.Value = mapof.Any{"type": "Note", "content": "<p>old</p>"}

	_, err := database.Collection("Object").InsertOne(ctx, object)
	require.NoError(t, err)

	_, matched, err := ObjectEditValue(ctx, collection, primitive.NewObjectID(), object.ObjectID, mapof.Any{"content": "<p>taken</p>"}, nil, 1000)
	require.NoError(t, err)
	require.False(t, matched, "another User")

	_, err = database.Collection("Object").UpdateOne(ctx, bson.M{"_id": object.ObjectID}, bson.M{"$set": bson.M{"deleteDate": 5}})
	require.NoError(t, err)

	_, matched, err = ObjectEditValue(ctx, collection, object.UserID, object.ObjectID, mapof.Any{"content": "<p>taken</p>"}, nil, 1000)
	require.NoError(t, err)
	require.False(t, matched, "a deleted message")

	var stored bson.M
	require.NoError(t, database.Collection("Object").FindOne(ctx, bson.M{"_id": object.ObjectID}).Decode(&stored))
	require.Equal(t, "<p>old</p>", stored["value"].(bson.M)["content"])
}

// TestObjectEditValue_EditAndTallyInEitherOrder confirms a text edit and a poll tally, each written from
// what its own server loaded, keep both changes in either order, and the second returns the merged value
func TestObjectEditValue_EditAndTallyInEitherOrder(t *testing.T) {

	database := newWatchTestDatabase(t)
	ctx := context.Background()
	collection := mongodb.NewSession(database).Collection("Object")

	edit := mapof.Any{"content": "<p>Burritos?</p>", "updated": "2026-12-02T00:00:00Z"}
	tally := mapof.Any{"oneOf": []any{mapof.Any{"type": "Note", "name": "Tacos", "replies": mapof.Any{"type": "Collection", "totalItems": 2}}}, "votersCount": 2}

	for name, order := range map[string][]mapof.Any{"edit then tally": {edit, tally}, "tally then edit": {tally, edit}} {

		object := model.NewObject()
		object.UserID = primitive.NewObjectID()
		object.Value = mapof.Any{"type": "Question", "content": "<p>Lunch?</p>", "votersCount": 0, "to": []any{"https://remote.example/@bob"}}

		_, err := database.Collection("Object").InsertOne(ctx, object)
		require.NoError(t, err)

		var last mapof.Any

		for _, set := range order {
			value, matched, err := ObjectEditValue(ctx, collection, object.UserID, object.ObjectID, set, nil, 1000)
			require.NoError(t, err, name)
			require.True(t, matched, name)
			last = value
		}

		require.Equal(t, "<p>Burritos?</p>", last["content"], name)
		require.EqualValues(t, 2, last["votersCount"], name)
		require.NotEmpty(t, last["oneOf"], name)
		require.Equal(t, bson.A{"https://remote.example/@bob"}, last["to"], name)
	}
}
