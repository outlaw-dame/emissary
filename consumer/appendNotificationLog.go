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
// /@me/streams/notifications serves. Notification.appendNotificationLog publishes it post-commit.
// The append itself is safe on any server: Notification.AppendLog is a compare-and-set that
// only the database arbitrates, and every server's change watcher wakes its own readers.
func AppendNotificationLog(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.AppendNotificationLog"

	log.Trace().Msg("Task: AppendNotificationLog")

	userID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid 'userId' argument", args.GetString("userId")))
	}

	notificationID, err := primitive.ObjectIDFromHex(args.GetString("notificationId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid 'notificationId' argument", args.GetString("notificationId")))
	}

	entry := model.NotificationLogEntry{
		NotificationID: notificationID,
		Type:           args.GetString("type"),
		CreateDate:     time.Now().UnixMilli(),
	}

	if _, err := factory.Notification().AppendLog(session.Context(), session, userID, entry); err != nil {
		return queue.Error(derp.Wrap(err, location, "Appending to notification log", userID))
	}

	return queue.Success()
}
