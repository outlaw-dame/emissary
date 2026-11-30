package service

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AppendLog adds one entry to the User's NotificationLog, the durable stream behind
// /@me/streams/notifications, and returns the number it was given. Safe on any number of servers:
// the append is a compare-and-set that only the database arbitrates.
func (service *Notification) AppendLog(ctx context.Context, session data.Session, userID primitive.ObjectID, entry model.NotificationLogEntry) (int64, error) {

	const location = "service.Notification.AppendLog"

	sequence, err := queries.AppendNotificationLog(ctx, session, userID, entry)

	if err != nil {
		return 0, derp.Wrap(err, location, "Appending to notification log", userID)
	}

	return sequence, nil
}

// LoadLog returns the User's NotificationLog. A User who never had a notification gets an empty log.
func (service *Notification) LoadLog(ctx context.Context, session data.Session, userID primitive.ObjectID) (model.NotificationLog, error) {

	const location = "service.Notification.LoadLog"

	result, err := queries.LoadNotificationLog(ctx, session, userID)

	if err != nil {
		return model.NotificationLog{}, derp.Wrap(err, location, "Loading notification log", userID)
	}

	return result, nil
}
