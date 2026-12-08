package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AppendNotificationLog adds one entry to a User's NotificationLog, the durable stream that
// /@me/streams/notifications serves. Notification.appendNotificationLog publishes it post-commit, both for a
// notification that surfaces and for a change to what the User's unread dot shows.
// The append itself is safe on any server: Notification.AppendLog is a compare-and-set that
// only the database arbitrates, and every server's change watcher wakes its own readers.
func AppendNotificationLog(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.AppendNotificationLog"

	log.Trace().Msg("Task: AppendNotificationLog")

	userID, entry, err := notificationLogEntry(args)

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid arguments"))
	}

	if _, err := factory.Notification().AppendLog(session.Context(), session, userID, entry); err != nil {
		return queue.Error(derp.Wrap(err, location, "Appending to notification log", userID))
	}

	return queue.Success()
}

// notificationLogEntry reads the owner and the entry from a task's arguments.  A bulk change (mark all read, a
// delete) names no single Notification, so 'notificationId' is optional; present but malformed is still an error.
func notificationLogEntry(args mapof.Any) (primitive.ObjectID, model.NotificationLogEntry, error) {

	const location = "consumer.notificationLogEntry"

	userID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return primitive.NilObjectID, model.NotificationLogEntry{}, derp.Wrap(err, location, "Invalid 'userId' argument", args.GetString("userId"))
	}

	notificationID := primitive.NilObjectID

	if text := args.GetString("notificationId"); text != "" {

		notificationID, err = primitive.ObjectIDFromHex(text)

		if err != nil {
			return primitive.NilObjectID, model.NotificationLogEntry{}, derp.Wrap(err, location, "Invalid 'notificationId' argument", text)
		}
	}

	return userID, model.NotificationLogEntry{
		NotificationID: notificationID,
		Type:           args.GetString("type"),
		CreateDate:     time.Now().UnixMilli(),
	}, nil
}
