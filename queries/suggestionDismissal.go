package queries

import (
	"context"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// UpsertSuggestionDismissal records that a User dismissed a suggested account, in one atomic write, and
// reports whether the row is new.  Two servers dismissing the same account at once leave one row: the upsert
// matches an existing row, and idx_SuggestionDismissal_User_Actor turns a lost race into a duplicate-key
// error, which means the other writer already recorded it.  An existing row keeps its first date.
func UpsertSuggestionDismissal(ctx context.Context, collection data.Collection, userID primitive.ObjectID, actorID string, nowMillis int64) (bool, error) {

	const location = "queries.UpsertSuggestionDismissal"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	// RULE: actorID comes from the request. It is a string, and $eq keeps it a value to compare, never an operator
	filter := bson.M{"userId": userID, "actorId": bson.M{"$eq": actorID}}

	update := bson.M{"$setOnInsert": bson.M{
		"_id":        primitive.NewObjectID(),
		"userId":     userID,
		"actorId":    actorID,
		"createDate": nowMillis,
	}}

	result, err := m.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return false, derp.Wrap(err, location, "Recording dismissal", userID)
	}

	return result.UpsertedCount > 0, nil
}
