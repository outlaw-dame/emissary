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

/******************************************
 * Access Log
 *
 * Each Identity has one AccessLog document, built exactly like a User's
 * NotificationLog (notificationLog.go): a counter and the newest entries, each
 * appended by ONE atomic update, so any number of servers can append at once
 * and a reader never sees a gap. It is the durable stream behind
 * /@guest/streams/access, which tells an open page that its reader's access
 * changed (a purchase landed, or a subscription ended) so it can reload.
 ******************************************/

// AccessLogCollection is the collection that holds every Identity's access log
const AccessLogCollection = "AccessLog"

// AccessLogRetain is how many entries each access log keeps. A reader only needs to know that
// something changed since it last looked, so a short log is enough: a reader further behind is
// told the older entries are gone, and reloads, which is what any entry would have asked of it.
const AccessLogRetain = 20

// AppendAccessLog adds one entry to the Identity's access log and returns the sequence it was given.
func AppendAccessLog(ctx context.Context, session data.Session, identityID primitive.ObjectID, createDate int64) (int64, error) {

	const location = "queries.AppendAccessLog"

	sequence, err := appendLog(ctx, session, AccessLogCollection, identityID, AccessLogRetain, bson.M{
		"createDate": bson.M{"$literal": createDate},
	})

	if err != nil {
		return 0, derp.Wrap(err, location, "Appending to access log", identityID)
	}

	return sequence, nil
}

// LoadAccessLogAfter returns one page of the Identity's access log for a reader at `after`: the counter,
// the oldest retained sequence, and at most `limit` entries numbered above `after`, oldest first.
// An Identity whose access never changed gets an empty page, not an error.
func LoadAccessLogAfter(ctx context.Context, session data.Session, identityID primitive.ObjectID, after int64, limit int) (model.AccessLogPage, error) {
	return loadLogAfter(ctx, session, AccessLogCollection, identityID, after, limit)
}

// DeleteAccessLog removes the Identity's access log. Its next change starts a new log from 1, and every
// browser still holding an offset into the old one is told it is gone.
func DeleteAccessLog(ctx context.Context, session data.Session, identityID primitive.ObjectID) error {
	return deleteLog(ctx, session, AccessLogCollection, identityID)
}

/******************************************
 * Shared by every per-owner log
 ******************************************/

// loadLogAfter returns one page of the log document `ownerID` in `collectionName` (a log whose entries are a
// number and a date) for a reader at `after`. An owner whose log was never written gets an empty page, not an error.
func loadLogAfter(ctx context.Context, session data.Session, collectionName string, ownerID primitive.ObjectID, after int64, limit int) (model.AccessLogPage, error) {

	const location = "queries.loadLogAfter"

	collection := mongoCollection(session.Collection(collectionName))

	if collection == nil {
		return model.AccessLogPage{}, derp.Internal(location, "Collection must be a MongoDB collection", collectionName)
	}

	result := model.AccessLogPage{}

	if err := collection.FindOne(ctx, bson.M{"_id": ownerID}, logPageProjection(after, limit)).Decode(&result); err != nil {

		if errors.Is(err, mongo.ErrNoDocuments) {
			return model.AccessLogPage{}, nil
		}

		return model.AccessLogPage{}, derp.Wrap(err, location, "Loading log page", collectionName, ownerID)
	}

	return result, nil
}

// deleteLog removes the log document `ownerID` in `collectionName`.
func deleteLog(ctx context.Context, session data.Session, collectionName string, ownerID primitive.ObjectID) error {

	const location = "queries.deleteLog"

	collection := mongoCollection(session.Collection(collectionName))

	if collection == nil {
		return derp.Internal(location, "Collection must be a MongoDB collection", collectionName)
	}

	if _, err := collection.DeleteOne(ctx, bson.M{"_id": ownerID}); err != nil {
		return derp.Wrap(err, location, "Deleting log", collectionName, ownerID)
	}

	return nil
}

// appendLog appends one entry to the log document `ownerID` in `collectionName`, and returns the sequence it
// was given. The entry's fields must already be wrapped in $literal; appendLog adds its `seq`. It is safe with
// any number of servers appending to the same log at once, because the whole append is ONE atomic update:
// MongoDB numbers the entry from the counter it increments in the same write.
func appendLog(ctx context.Context, session data.Session, collectionName string, ownerID primitive.ObjectID, retain int, fields bson.M) (int64, error) {

	const location = "queries.appendLog"

	collection := mongoCollection(session.Collection(collectionName))

	if collection == nil {
		return 0, derp.Internal(location, "Collection must be a MongoDB collection", collectionName)
	}

	// RULE: Upserting the same _id from two servers at the instant the log is first created can
	// fail with a duplicate key on one of them. The other's insert won, so the retry updates it.
	for attempt := 0; attempt < 2; attempt++ {

		var result struct {
			Sequence int64 `bson:"seq"`
		}

		err := collection.FindOneAndUpdate(ctx,
			bson.M{"_id": ownerID},
			appendLogPipeline(retain, fields),
			options.FindOneAndUpdate().
				SetUpsert(true).
				SetReturnDocument(options.After).
				SetProjection(bson.M{"seq": 1}),
		).Decode(&result)

		if err == nil {
			return result.Sequence, nil
		}

		if mongo.IsDuplicateKeyError(err) {
			continue
		}

		return 0, derp.Wrap(err, location, "Appending to log", collectionName, ownerID)
	}

	return 0, derp.Internal(location, "Log could not be created", collectionName, ownerID)
}

// appendLogPipeline is the update that appends one entry. Its first stage increments the counter (from 0
// on a new log), and its second appends the entry numbered with that new value and keeps only the newest
// `retain` entries.
//
// RULE: Every value from Go goes through $literal (the caller wraps `fields`), so a string that begins with
// "$" is stored as text rather than read as a field path. `seq` is the only computed field, and it is a
// scalar, so none of this is the array-broadcasting $set described in AGENTS.md: `entries` is rebuilt with
// $concatArrays, which treats the existing array as one array.
func appendLogPipeline(retain int, fields bson.M) mongo.Pipeline {

	entry := bson.M{"seq": "$seq"}

	for key, value := range fields {
		entry[key] = value
	}

	return mongo.Pipeline{
		{{Key: "$set", Value: bson.M{
			"seq": bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$seq", 0}}, 1}},
		}}},
		{{Key: "$set", Value: bson.M{
			"entries": bson.M{"$slice": bson.A{
				bson.M{"$concatArrays": bson.A{
					bson.M{"$ifNull": bson.A{"$entries", bson.A{}}},
					bson.A{entry},
				}},
				-retain,
			}},
		}}},
	}
}

// logPageProjection computes one page of a per-owner log in the database (MongoDB 4.4 or later, which allows
// aggregation expressions in a find projection): the counter, the oldest retained sequence, and at most
// `limit` entries numbered above `after`. A `limit` of 0 or less returns the counters alone.
func logPageProjection(after int64, limit int) *options.FindOneOptions {

	projection := bson.M{
		"_id":      0,
		"seq":      1,
		"earliest": bson.M{"$ifNull": bson.A{bson.M{"$arrayElemAt": bson.A{"$entries.seq", 0}}, 0}},
	}

	if limit > 0 {
		projection["entries"] = bson.M{"$slice": bson.A{
			bson.M{"$filter": bson.M{
				"input": bson.M{"$ifNull": bson.A{"$entries", bson.A{}}},
				"cond":  bson.M{"$gt": bson.A{"$$this.seq", after}},
			}},
			limit,
		}}
	}

	return options.FindOne().SetProjection(projection)
}
