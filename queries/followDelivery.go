package queries

import (
	"context"
	"time"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// CollectionFollowDelivery holds one small record per Following, saying whether the last Follow we queued for
// it has finished its delivery.  It is a collection of its own, written only with field-scoped updates, because
// a Following is saved whole: a poll that loaded the row before the Follow was delivered would otherwise write
// its stale copy back over the answer.
const CollectionFollowDelivery = "FollowDelivery"

// followDeliveryKeep is how long a record is kept after its last write.  An Undo is held for far less than this.
const followDeliveryKeep = 30 * 24 * time.Hour

// FollowDeliveryQueued records that a Follow for this Following was just queued, so it counts as in flight until
// FollowDeliveryFinished says otherwise.
func FollowDeliveryQueued(ctx context.Context, collection data.Collection, userID primitive.ObjectID, followingID primitive.ObjectID, now time.Time) error {

	return followDeliveryWrite(ctx, collection, followingID, now, bson.M{
		"$set": bson.M{
			"userId":   userID,
			"queued":   now.UnixMilli(),
			"expireAt": now.Add(followDeliveryKeep),
		},
	})
}

// FollowDeliveryFinished records that the Follow for this Following was delivered, or abandoned after its last
// retry.  Either way nothing more of it will arrive later, so an Undo no longer has to wait.  The time only ever
// moves forward, so a late or repeated report cannot undo a newer one.
func FollowDeliveryFinished(ctx context.Context, collection data.Collection, userID primitive.ObjectID, followingID primitive.ObjectID, now time.Time) error {

	return followDeliveryWrite(ctx, collection, followingID, now, bson.M{
		"$max":         bson.M{"settled": now.UnixMilli()},
		"$set":         bson.M{"expireAt": now.Add(followDeliveryKeep)},
		"$setOnInsert": bson.M{"userId": userID},
	})
}

// followDeliveryWrite applies an update to one Following's record, creating the record if there is none
func followDeliveryWrite(ctx context.Context, collection data.Collection, followingID primitive.ObjectID, now time.Time, update bson.M) error {

	const location = "queries.followDeliveryWrite"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	if _, err := mongoCollection.UpdateOne(ctx, bson.M{"_id": followingID}, update, options.Update().SetUpsert(true)); err != nil {
		return derp.Wrap(err, location, "Saving delivery state", followingID)
	}

	return nil
}

// FollowDeliveryState returns when (in Unix milliseconds) the last Follow for this Following was queued, and when
// a Follow last finished.  A Following with no record returns zeros: nothing is known to be in flight.  Only the
// User's own record is read, so one User cannot learn about another's follow.
func FollowDeliveryState(ctx context.Context, collection data.Collection, userID primitive.ObjectID, followingID primitive.ObjectID) (queued int64, settled int64, err error) {

	const location = "queries.FollowDeliveryState"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return 0, 0, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	var record struct {
		Queued  int64 `bson:"queued"`
		Settled int64 `bson:"settled"`
	}

	if err := mongoCollection.FindOne(ctx, bson.M{"_id": followingID, "userId": userID}).Decode(&record); err != nil {

		if err == mongo.ErrNoDocuments {
			return 0, 0, nil
		}

		return 0, 0, derp.Wrap(err, location, "Loading delivery state", followingID)
	}

	return record.Queued, record.Settled, nil
}
