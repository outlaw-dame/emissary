package queries

import (
	"context"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ObjectEditValue writes the named properties into one live Object's `value`, and removes the
// properties named in `unset`, with one conditional update matched on the Object's owner.  Only the
// properties named change, so a write made meanwhile to any other property (a poll's `closed`, its
// counts) survives.  It returns FALSE when no live Object of that User matched.
func ObjectEditValue(ctx context.Context, collection data.Collection, userID primitive.ObjectID, objectID primitive.ObjectID, set mapof.Any, unset []string, nowMillis int64) (bool, error) {

	const location = "queries.ObjectEditValue"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"_id":        objectID,
		"userId":     userID,
		"deleteDate": 0,
	}

	setValues := bson.M{"updateDate": nowMillis}

	for key, value := range set {
		setValues["value."+key] = value
	}

	update := bson.M{
		"$set": setValues,
		"$inc": bson.M{"signature": 1},
	}

	if len(unset) > 0 {
		unsetValues := bson.M{}

		for _, key := range unset {
			unsetValues["value."+key] = ""
		}

		update["$unset"] = unsetValues
	}

	result, err := m.UpdateOne(ctx, filter, update)

	if err != nil {
		return false, derp.Wrap(err, location, "Editing object", objectID)
	}

	return result.MatchedCount == 1, nil
}
