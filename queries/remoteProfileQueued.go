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

// RemoteProfileQueuedRecently returns which of the provided actors were queued for a read at or after `cutoff`
// (Unix epoch SECONDS), by any server.  An actor never queued is missing from the result.
func RemoteProfileQueuedRecently(ctx context.Context, collection data.Collection, actorIDs []string, cutoff int64) (map[string]bool, error) {

	const location = "queries.RemoteProfileQueuedRecently"

	result := make(map[string]bool)

	if len(actorIDs) == 0 {
		return result, nil
	}

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{"actorId": bson.M{"$in": actorIDs}, "queuedDate": bson.M{"$gte": cutoff}}
	cursor, err := m.Find(ctx, filter, options.Find().SetProjection(bson.M{"_id": 0, "actorId": 1}))

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying queued actors")
	}

	rows := make([]struct {
		ActorID string `bson:"actorId"`
	}, 0)

	if err := cursor.All(ctx, &rows); err != nil {
		return nil, derp.Wrap(err, location, "Reading queued actors")
	}

	for _, row := range rows {
		result[row.ActorID] = true
	}

	return result, nil
}

// ClaimRemoteProfileQueue records that an actor is being queued for a read now, and reports whether this caller
// won the claim.  It is one atomic upsert that matches only a row older than `cutoff` (Unix epoch SECONDS), so
// when several servers try to queue the same actor at once, exactly one of them claims it:
//
//   - no row yet: the first writer inserts one, and idx_RemoteProfileQueued_Actor refuses every other insert
//     with a duplicate-key error, which reads as "someone else claimed it"
//   - a row older than the cutoff: the first writer moves its date to now, and every later writer's filter no
//     longer matches, so its upsert tries an insert and is refused the same way
//   - a row at or after the cutoff: nobody claims it
func ClaimRemoteProfileQueue(ctx context.Context, collection data.Collection, actorID string, now int64, cutoff int64) (bool, error) {

	const location = "queries.ClaimRemoteProfileQueue"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	// actorId is copied into an inserted row from the filter's equality; queuedDate's $lt is not
	filter := bson.M{"actorId": actorID, "queuedDate": bson.M{"$lt": cutoff}}

	update := bson.M{
		"$set":         bson.M{"queuedDate": now},
		"$setOnInsert": bson.M{"_id": primitive.NewObjectID()},
	}

	result, err := m.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return false, derp.Wrap(err, location, "Claiming queue entry", actorID)
	}

	return (result.ModifiedCount > 0) || (result.UpsertedCount > 0), nil
}
