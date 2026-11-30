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
 * Notification Log
 *
 * Each User has one NotificationLog document: a counter (`seq`) and the newest
 * NotificationLogRetain entries, each numbered with the counter's value when it
 * was appended. It is the durable stream behind /@me/streams/notifications
 * (see tools/durablestream), so a browser that missed some entries can ask for
 * everything after the last one it saw.
 *
 * The whole log is one document so that MongoDB alone orders the appends:
 * an append is one atomic update that increments `seq` and stores the entry
 * under the new value, so a reader sees entries 1..seq or nothing new, never
 * a gap that a slower writer fills later.
 ******************************************/

// NotificationLogCollection is the collection that holds every User's notification log
const NotificationLogCollection = "NotificationLog"

// NotificationLogRetain is how many entries each log keeps. A reader further behind than this
// is told the older entries are gone, and refetches the whole notification list instead.
const NotificationLogRetain = 200

// AppendNotificationLog adds one entry to the User's log and returns the sequence it was given.
// It is safe with any number of servers appending to the same log at once, because the whole append
// is ONE atomic update of the User's log document: MongoDB numbers the entry from the counter it
// increments in the same write, so no writer ever reads a counter and races another to use it.
//
// (It used to read the counter and compare-and-set it, retrying when another server won. Eight
// concurrent writers exhausted its eight retries on a real replica set, and the loser's entry was
// dropped, so a burst of likes on one User could lose entries.)
func AppendNotificationLog(ctx context.Context, session data.Session, userID primitive.ObjectID, entry model.NotificationLogEntry) (int64, error) {

	const location = "queries.AppendNotificationLog"

	collection := mongoCollection(session.Collection(NotificationLogCollection))

	if collection == nil {
		return 0, derp.Internal(location, "Collection must be a MongoDB collection")
	}

	// RULE: Upserting the same _id from two servers at the instant the log is first created can
	// fail with a duplicate key on one of them. The other's insert won, so the retry updates it.
	for attempt := 0; attempt < 2; attempt++ {

		result := model.NotificationLog{}

		err := collection.FindOneAndUpdate(ctx,
			bson.M{"_id": userID},
			appendNotificationLogPipeline(entry),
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

		return 0, derp.Wrap(err, location, "Appending to notification log", userID)
	}

	return 0, derp.Internal(location, "Notification log could not be created", userID)
}

// appendNotificationLogPipeline is the update that appends one entry. Its first stage increments the
// counter (from 0 on a new log), and its second appends the entry numbered with that new value and
// keeps only the newest NotificationLogRetain entries.
//
// RULE: Every value from Go goes through $literal, so a string that begins with "$" is stored as
// text rather than read as a field path. `seq` is the only computed field, and it is a scalar, so
// none of this is the array-broadcasting $set described in AGENTS.md: `entries` is rebuilt with
// $concatArrays, which treats the existing array as one array.
func appendNotificationLogPipeline(entry model.NotificationLogEntry) mongo.Pipeline {

	return mongo.Pipeline{
		{{Key: "$set", Value: bson.M{
			"seq": bson.M{"$add": bson.A{bson.M{"$ifNull": bson.A{"$seq", 0}}, 1}},
		}}},
		{{Key: "$set", Value: bson.M{
			"entries": bson.M{"$slice": bson.A{
				bson.M{"$concatArrays": bson.A{
					bson.M{"$ifNull": bson.A{"$entries", bson.A{}}},
					bson.A{bson.M{
						"seq":            "$seq",
						"notificationId": bson.M{"$literal": entry.NotificationID},
						"type":           bson.M{"$literal": entry.Type},
						"createDate":     bson.M{"$literal": entry.CreateDate},
					}},
				}},
				-NotificationLogRetain,
			}},
		}}},
	}
}

// LoadNotificationLog returns the User's whole log: its counter and every retained entry, oldest
// first. A User who never had a notification gets an empty log, not an error.
func LoadNotificationLog(ctx context.Context, session data.Session, userID primitive.ObjectID) (model.NotificationLog, error) {

	const location = "queries.LoadNotificationLog"

	collection := mongoCollection(session.Collection(NotificationLogCollection))

	if collection == nil {
		return model.NotificationLog{}, derp.Internal(location, "Collection must be a MongoDB collection")
	}

	result := model.NotificationLog{UserID: userID}

	if err := collection.FindOne(ctx, bson.M{"_id": userID}).Decode(&result); err != nil {

		if errors.Is(err, mongo.ErrNoDocuments) {
			return model.NotificationLog{UserID: userID}, nil
		}

		return model.NotificationLog{}, derp.Wrap(err, location, "Loading notification log", userID)
	}

	return result, nil
}

// LoadNotificationLogAfter returns one page of the User's log for a reader at `after`: the counter, the
// sequence of the oldest retained entry, and at most `limit` entries numbered above `after`, oldest first.
// MongoDB filters the entries, so a live reader that re-reads on every wake-up receives only what it has
// not seen, never the whole retained log. A `limit` of 0 or less returns the counters alone.
// A User who never had a notification gets an empty page, not an error.
func LoadNotificationLogAfter(ctx context.Context, session data.Session, userID primitive.ObjectID, after int64, limit int) (model.NotificationLogPage, error) {

	const location = "queries.LoadNotificationLogAfter"

	collection := mongoCollection(session.Collection(NotificationLogCollection))

	if collection == nil {
		return model.NotificationLogPage{}, derp.Internal(location, "Collection must be a MongoDB collection")
	}

	result := model.NotificationLogPage{}

	if err := collection.FindOne(ctx, bson.M{"_id": userID}, notificationLogPageProjection(after, limit)).Decode(&result); err != nil {

		if errors.Is(err, mongo.ErrNoDocuments) {
			return model.NotificationLogPage{}, nil
		}

		return model.NotificationLogPage{}, derp.Wrap(err, location, "Loading notification log page", userID)
	}

	return result, nil
}

// notificationLogPageProjection computes a NotificationLogPage in the database (MongoDB 4.4 or later,
// which allows aggregation expressions in a find projection)
func notificationLogPageProjection(after int64, limit int) *options.FindOneOptions {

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

// DeleteNotificationLog removes the User's log. Their next notification starts a new log from 1,
// and every browser still holding an offset into the old one is told it is gone.
func DeleteNotificationLog(ctx context.Context, session data.Session, userID primitive.ObjectID) error {

	const location = "queries.DeleteNotificationLog"

	collection := mongoCollection(session.Collection(NotificationLogCollection))

	if collection == nil {
		return derp.Internal(location, "Collection must be a MongoDB collection")
	}

	if _, err := collection.DeleteOne(ctx, bson.M{"_id": userID}); err != nil {
		return derp.Wrap(err, location, "Deleting notification log", userID)
	}

	return nil
}
