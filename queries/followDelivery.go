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
// FollowDeliveryFinished says otherwise.  The token names this one send.  It replaces the token of any Follow
// queued before it, so only the newest send can end the wait.
func FollowDeliveryQueued(ctx context.Context, collection data.Collection, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) error {

	const location = "queries.FollowDeliveryQueued"

	if token == "" {
		return derp.Internal(location, "A Follow needs a delivery token", followingID)
	}

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	update := bson.M{
		"$set": bson.M{
			"userId":   userID,
			"token":    token,
			"queued":   now.UnixMilli(),
			"expireAt": now.Add(followDeliveryKeep),
		},
	}

	if _, err := mongoCollection.UpdateOne(ctx, bson.M{"_id": followingID}, update, options.Update().SetUpsert(true)); err != nil {
		return derp.Wrap(err, location, "Saving delivery state", followingID)
	}

	return nil
}

// FollowDeliveryFinished records that the Follow with this token was delivered, or abandoned after its last
// retry.  Either way nothing more of it will arrive later, so an Undo no longer has to wait.
//
// It only counts when the token is the newest one queued for this Following and the record belongs to this User.
// A report from an older send (the same Following followed again, or resumed) matches nothing, so it cannot
// release the Undo of a newer Follow that is still on its way.  It never creates a record.  It returns whether a
// record was changed.
func FollowDeliveryFinished(ctx context.Context, collection data.Collection, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) (bool, error) {

	const location = "queries.FollowDeliveryFinished"

	// A Follow queued before tokens existed has none, and nothing to match
	if token == "" {
		return false, nil
	}

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{"_id": followingID, "userId": userID, "token": token}

	update := bson.M{
		"$max": bson.M{"settled": now.UnixMilli()},
		"$set": bson.M{"expireAt": now.Add(followDeliveryKeep)},
	}

	result, err := mongoCollection.UpdateOne(ctx, filter, update)

	if err != nil {
		return false, derp.Wrap(err, location, "Saving delivery state", followingID)
	}

	return result.MatchedCount > 0, nil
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
