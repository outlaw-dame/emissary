package service

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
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

// LoadLogAfter returns the page of the User's NotificationLog that a reader at `after` needs: the counters,
// and at most `limit` entries numbered above `after`. A User who never had a notification gets an empty page.
func (service *Notification) LoadLogAfter(ctx context.Context, session data.Session, userID primitive.ObjectID, after int64, limit int) (model.NotificationLogPage, error) {

	const location = "service.Notification.LoadLogAfter"

	result, err := queries.LoadNotificationLogAfter(ctx, session, userID, after, limit)

	if err != nil {
		return model.NotificationLogPage{}, derp.Wrap(err, location, "Loading notification log page", userID)
	}

	return result, nil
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

// appendNotificationLog adds an entry to a User's NotificationLog, the durable stream behind
// /@me/streams/notifications. Every change to what the User's unread dot shows goes through this one function:
// a notification that surfaces, and one read or deleted on any device. A notification that surfaces names itself,
// while a bulk change passes a zero notificationID and an empty type, and so names nothing: the entry says only
// that something changed, and the reader asks the badge endpoint what it looks like now.
//
// Post-commit, so a reader that wakes on the entry finds the change saved. Inline, so the entry (and every
// server's change watcher with it) follows the commit without waiting for a queue worker. A failed append
// costs readers only the live nudge: the change itself is saved.
func (service *Notification) appendNotificationLog(session data.Session, userID primitive.ObjectID, notificationID primitive.ObjectID, notificationType string) {

	if userID.IsZero() {
		return
	}

	arguments := mapof.Any{
		"hostname": uri.Hostname(service.host),
		"userId":   userID.Hex(),
	}

	if !notificationID.IsZero() {
		arguments["notificationId"] = notificationID.Hex()
		arguments["type"] = notificationType
	}

	postcommit.Publish(session, service.queue, "AppendNotificationLog", arguments, queue.WithInline())
}

// notificationChange is what a batch of writes did to one User's notifications, as far as their open views care
type notificationChange struct {
	unread bool // an unread Notification was read or removed, so the unread dot may have changed
	direct bool // a direct message was read or removed, so the conversation views may have changed
}

// notificationChanges collects the changes of one batch of writes, per User, so the batch announces once each
type notificationChanges map[primitive.ObjectID]notificationChange

// add records what removing this Notification does to its owner's views
func (changes notificationChanges) add(notification *model.Notification) {

	change := changes[notification.UserID]
	change.unread = change.unread || notification.NotRead()
	change.direct = change.direct || (notification.Type == model.NotificationTypeDirect)
	changes[notification.UserID] = change
}

// announceChanges tells each User's streams about the changes made to their notifications: the notification
// stream when the unread dot may have changed, and the conversation stream when a direct message did.  A batch
// that changed nothing (a read row removed, an empty one) announces nothing.
func (service *Notification) announceChanges(session data.Session, changes notificationChanges) {

	for userID, change := range changes {

		if change.unread {
			service.appendNotificationLog(session, userID, primitive.NilObjectID, "")
		}

		if change.direct {
			appendConversationLog(session, service.queue, service.host, userID)
		}
	}
}
