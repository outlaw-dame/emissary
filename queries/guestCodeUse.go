package queries

import (
	"context"
	"time"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// CollectionGuestCodeUse holds one tiny record for every guest sign-in code that has been used, so a code
// works once.  The record's _id names the code, and rows delete themselves shortly after the code would have
// expired anyway.
const CollectionGuestCodeUse = "GuestCodeUse"

// GuestCodeUseOnce marks the guest code as used, and reports whether this call was the one that used it.  Any
// later call for the same code, from this server or another, returns FALSE.
//
// The upsert on _id is the whole arbitration: only one caller can create the row.  A racing caller that gets a
// duplicate-key error lost the same race, so that counts as "already used" too.  The caller must pass a context
// that is NOT inside a transaction.  A rolled-back sign-in should not give the code back, and a write conflict
// inside a transaction would only make the driver run the handler again.
func GuestCodeUseOnce(ctx context.Context, collection data.Collection, codeID string, expireAt time.Time) (bool, error) {

	const location = "queries.GuestCodeUseOnce"

	if codeID == "" {
		return false, derp.Internal(location, "A guest code needs an ID")
	}

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	result, err := mongoCollection.UpdateOne(
		ctx,
		bson.M{"_id": codeID},
		bson.M{"$setOnInsert": bson.M{"expireAt": expireAt}},
		options.Update().SetUpsert(true),
	)

	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return false, derp.Wrap(err, location, "Marking guest code as used")
	}

	return result.UpsertedCount > 0, nil
}

// GuestCodeRelease removes the used mark from a code, so it can be used again.  It is for a sign-in that failed
// before it gave the guest anything.  Releasing a code that is not marked is not an error.
func GuestCodeRelease(ctx context.Context, collection data.Collection, codeID string) error {

	const location = "queries.GuestCodeRelease"

	if codeID == "" {
		return derp.Internal(location, "A guest code needs an ID")
	}

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	if _, err := mongoCollection.DeleteOne(ctx, bson.M{"_id": codeID}); err != nil {
		return derp.Wrap(err, location, "Releasing guest code")
	}

	return nil
}
