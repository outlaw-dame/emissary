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
 * an append is a compare-and-set on `seq`, and a reader sees entries
 * 1..seq or nothing new, never a gap that a slower writer fills later.
 ******************************************/

// NotificationLogCollection is the collection that holds every User's notification log
const NotificationLogCollection = "NotificationLog"

// NotificationLogRetain is how many entries each log keeps. A reader further behind than this
// is told the older entries are gone, and refetches the whole notification list instead.
const NotificationLogRetain = 200

// notificationLogAttempts bounds the compare-and-set retries of one append. Each retry means
// another server appended to the same log in the same instant, so a handful is plenty.
const notificationLogAttempts = 8

// AppendNotificationLog adds one entry to the User's log and returns the sequence it was given.
// It is safe with any number of servers appending to the same log at once: only the database
// decides which append wins each sequence number.
func AppendNotificationLog(ctx context.Context, session data.Session, userID primitive.ObjectID, entry model.NotificationLogEntry) (int64, error) {

	const location = "queries.AppendNotificationLog"

	collection := mongoCollection(session.Collection(NotificationLogCollection))

	if collection == nil {
		return 0, derp.Internal(location, "Collection must be a MongoDB collection")
	}

	for attempt := 0; attempt < notificationLogAttempts; attempt++ {

		// Read the current counter (only the counter: the entries are not needed to append)
		current := model.NotificationLog{}
		err := collection.FindOne(ctx, bson.M{"_id": userID}, findCounterOnly()).Decode(&current)

		switch {

		// The User has no log yet, so start one with this entry as number 1
		case errors.Is(err, mongo.ErrNoDocuments):

			entry.Sequence = 1

			_, err := collection.InsertOne(ctx, model.NotificationLog{
				UserID:   userID,
				Sequence: 1,
				Entries:  []model.NotificationLogEntry{entry},
			})

			if err == nil {
				return 1, nil
			}

			// RULE: Another server created the log first, so append to theirs on the next pass
			if mongo.IsDuplicateKeyError(err) {
				continue
			}

			return 0, derp.Wrap(err, location, "Creating notification log", userID)

		case err != nil:
			return 0, derp.Wrap(err, location, "Reading notification log counter", userID)
		}

		// Compare-and-set: the update applies only if nobody appended since the read above
		entry.Sequence = current.Sequence + 1

		result, err := collection.UpdateOne(ctx,
			bson.M{"_id": userID, "seq": current.Sequence},
			bson.M{
				"$set": bson.M{"seq": entry.Sequence},
				"$push": bson.M{"entries": bson.M{
					"$each":  []model.NotificationLogEntry{entry},
					"$slice": -NotificationLogRetain,
				}},
			},
		)

		if err != nil {
			return 0, derp.Wrap(err, location, "Appending to notification log", userID)
		}

		if result.MatchedCount == 1 {
			return entry.Sequence, nil
		}

		// MatchedCount is 0: another server took this sequence number, so read the counter again
	}

	return 0, derp.Internal(location, "Notification log is too busy; gave up appending", userID, notificationLogAttempts)
}

// findCounterOnly reads a log's counter without its entries
func findCounterOnly() *options.FindOneOptions {
	return options.FindOne().SetProjection(bson.M{"seq": 1})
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
