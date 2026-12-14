package queries

import (
	"context"
	"errors"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// UpsertSavedCollection saves a Collection for a User in one atomic write, and returns the row along with
// whether this call created it.  Two servers saving the same Collection at once leave one row: the upsert
// matches an existing row, and idx_SavedCollection_User_Collection turns a lost race into a duplicate-key
// error, so the loser reads the winner's row and reports that it was not created.  An existing row keeps
// its first date.
func UpsertSavedCollection(ctx context.Context, collection data.Collection, userID primitive.ObjectID, collectionID string, nowMillis int64) (model.SavedCollection, bool, error) {

	const location = "queries.UpsertSavedCollection"

	m := mongoCollection(collection)

	if m == nil {
		return model.SavedCollection{}, false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	// RULE: collectionID comes from the request. It is a string, and $eq keeps it a value to compare, never an operator
	filter := bson.M{"userId": userID, "collectionId": bson.M{"$eq": collectionID}}

	newID := primitive.NewObjectID()

	update := bson.M{"$setOnInsert": bson.M{
		"_id":          newID,
		"userId":       userID,
		"collectionId": collectionID,
		"createDate":   nowMillis,
	}}

	opts := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	var saved model.SavedCollection
	err := m.FindOneAndUpdate(ctx, filter, update, opts).Decode(&saved)

	if err == nil {
		return saved, saved.SavedCollectionID == newID, nil
	}

	// A lost race: the other writer's row is there now
	if mongo.IsDuplicateKeyError(err) {
		if err := m.FindOne(ctx, filter).Decode(&saved); err != nil {
			return model.SavedCollection{}, false, derp.Wrap(err, location, "Reading the Collection saved by another request", userID, collectionID)
		}
		return saved, false, nil
	}

	if errors.Is(err, mongo.ErrNoDocuments) {
		return model.SavedCollection{}, false, derp.Internal(location, "Saved Collection was not returned", userID, collectionID)
	}

	return model.SavedCollection{}, false, derp.Wrap(err, location, "Saving Collection", userID, collectionID)
}

// CountSavedCollections returns how many Users saved each of the provided Collections, in one query.
// Collections that nobody saved are absent from the result.
func CountSavedCollections(ctx context.Context, collection data.Collection, collectionIDs []string) (map[string]int, error) {

	const location = "queries.CountSavedCollections"

	result := make(map[string]int, len(collectionIDs))

	if len(collectionIDs) == 0 {
		return result, nil
	}

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	pipeline := []bson.M{
		{"$match": bson.M{"collectionId": bson.M{"$in": collectionIDs}}},
		{"$group": bson.M{"_id": "$collectionId", "count": bson.M{"$sum": 1}}},
	}

	rows, err := Aggregate[struct {
		CollectionID string `bson:"_id"`
		Count        int    `bson:"count"`
	}](ctx, m, pipeline)

	if err != nil {
		return nil, derp.Wrap(err, location, "Counting saved Collections")
	}

	for _, row := range rows {
		result[row.CollectionID] = row.Count
	}

	return result, nil
}

// SavedCollectionAny returns TRUE when any User has saved any Collection.  It is one read of at most one row.
func SavedCollectionAny(ctx context.Context, collection data.Collection) (bool, error) {

	const location = "queries.SavedCollectionAny"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	found, err := hasDocument(ctx, m, bson.M{}, "")

	if err != nil {
		return false, derp.Wrap(err, location, "Finding saved Collections")
	}

	return found, nil
}
