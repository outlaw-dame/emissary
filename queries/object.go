package queries

import (
	"context"
	"errors"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// ObjectEditValue writes the named properties into one live Object's `value`, and removes the
// properties named in `unset`, with one conditional update matched on the Object's owner.  Only the
// properties named change, so a write made meanwhile to any other property (a poll's `closed`, its
// counts) survives.  It returns the Object's value as stored after the write, so whatever is sent
// from it carries every other writer's changes too, and FALSE when no live Object of that User matched.
func ObjectEditValue(ctx context.Context, collection data.Collection, userID primitive.ObjectID, objectID primitive.ObjectID, set mapof.Any, unset []string, nowMillis int64) (mapof.Any, bool, error) {

	const location = "queries.ObjectEditValue"

	m := mongoCollection(collection)

	if m == nil {
		return nil, false, derp.Internal(location, "Invalid collection")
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

	result := struct {
		Value mapof.Any `bson:"value"`
	}{}

	err := m.FindOneAndUpdate(ctx, filter, update,
		options.FindOneAndUpdate().SetReturnDocument(options.After).SetProjection(bson.M{"value": 1}),
	).Decode(&result)

	if errors.Is(err, mongo.ErrNoDocuments) {
		return nil, false, nil
	}

	if err != nil {
		return nil, false, derp.Wrap(err, location, "Editing object", objectID)
	}

	return result.Value, true, nil
}
