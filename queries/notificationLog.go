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

	sequence, err := appendLog(ctx, session, NotificationLogCollection, userID, NotificationLogRetain, notificationLogFields(entry))

	if err != nil {
		return 0, derp.Wrap(err, location, "Appending to notification log", userID)
	}

	return sequence, nil
}

// notificationLogFields are the stored fields of one NotificationLog entry, besides the `seq` that
// appendLog numbers it with.  Each goes through $literal (see appendLogPipeline).
func notificationLogFields(entry model.NotificationLogEntry) bson.M {
	return bson.M{
		"notificationId": bson.M{"$literal": entry.NotificationID},
		"type":           bson.M{"$literal": entry.Type},
		"createDate":     bson.M{"$literal": entry.CreateDate},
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

	if err := collection.FindOne(ctx, bson.M{"_id": userID}, logPageProjection(after, limit)).Decode(&result); err != nil {

		if errors.Is(err, mongo.ErrNoDocuments) {
			return model.NotificationLogPage{}, nil
		}

		return model.NotificationLogPage{}, derp.Wrap(err, location, "Loading notification log page", userID)
	}

	return result, nil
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
