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

// The TagBackfill collection is a ledger of the backfills that followed hashtags have started: one
// row per (User, tag), stamped with the Unix second it last ran.  It exists only to bound backfills,
// which reach other servers, so nothing reads it but the three functions here, and no model type
// stands behind it.  Rows are hard-deleted by the sweep once they no longer count.

// TagBackfillClaim records that a backfill of one tag for one User starts now, and returns FALSE when
// one already started after the cutoff (Unix seconds).  The claim is one upsert against the unique
// (userId, value) index, so two servers starting the same backfill at once claim it once: the filter
// matches only a row older than the cutoff, and when a newer row exists the upsert's insert is
// refused as a duplicate key.
func TagBackfillClaim(ctx context.Context, collection data.Collection, userID primitive.ObjectID, value string, now int64, cutoff int64) (bool, error) {

	const location = "queries.TagBackfillClaim"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"userId":     userID,
		"value":      value,
		"createDate": bson.M{"$lt": cutoff},
	}

	update := bson.M{
		"$set":         bson.M{"createDate": now},
		"$setOnInsert": bson.M{"_id": primitive.NewObjectID()},
	}

	if _, err := m.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true)); err != nil {

		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}

		return false, derp.Wrap(err, location, "Claiming backfill", userID, value)
	}

	return true, nil
}

// TagBackfillCount returns how many backfills started at or after `since` (Unix seconds): the
// User's own, or, with a zero userID, the whole domain's
func TagBackfillCount(ctx context.Context, collection data.Collection, userID primitive.ObjectID, since int64) (int64, error) {

	const location = "queries.TagBackfillCount"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{"createDate": bson.M{"$gte": since}}

	if !userID.IsZero() {
		filter["userId"] = userID
	}

	result, err := m.CountDocuments(ctx, filter)

	if err != nil {
		return 0, derp.Wrap(err, location, "Counting backfills", userID)
	}

	return result, nil
}

// TagBackfillPurge removes the ledger rows from before the cutoff (Unix seconds), which no limit
// counts any more, and returns how many it removed
func TagBackfillPurge(ctx context.Context, collection data.Collection, cutoff int64) (int64, error) {

	const location = "queries.TagBackfillPurge"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	result, err := m.DeleteMany(ctx, bson.M{"createDate": bson.M{"$lt": cutoff}})

	if err != nil {
		return 0, derp.Wrap(err, location, "Purging backfill ledger")
	}

	return result.DeletedCount, nil
}
