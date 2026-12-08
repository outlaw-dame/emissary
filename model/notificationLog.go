package model

import "go.mongodb.org/mongo-driver/bson/primitive"

// NotificationLog is one User's durable notification stream: a counter and the newest entries, each
// numbered with the counter's value when it was appended. It is stored as one document per User
// (collection "NotificationLog", keyed by the UserID) so that the database alone orders appends.
// See queries/notificationLog.go and handler/stream_notifications.go.
type NotificationLog struct {
	UserID   primitive.ObjectID     `bson:"_id"`     // The User who owns this log
	Sequence int64                  `bson:"seq"`     // The number given to the newest entry (0 = nothing ever appended)
	Entries  []NotificationLogEntry `bson:"entries"` // The newest entries, oldest first, numbered without gaps
}

// NotificationLogEntry is one entry in a NotificationLog. It says the User's unread notifications may have
// changed, and carries nothing a reader could not already see in the User's notification list. A notification
// that surfaced names itself; a bulk change (read, deleted) names none, and leaves NotificationID zero.
type NotificationLogEntry struct {
	Sequence       int64              `bson:"seq"`            // This entry's number in the log, from 1
	NotificationID primitive.ObjectID `bson:"notificationId"` // The Notification that was saved, or zero for a bulk change
	Type           string             `bson:"type"`           // The Notification's Type (REPLY, LIKE, FOLLOW ...)
	CreateDate     int64              `bson:"createDate"`     // Unix milliseconds when the entry was appended
}

// NotificationLogPage is what a reader at one offset needs from a NotificationLog. It is computed by a
// projection (queries.LoadNotificationLogAfter) and never stored.
type NotificationLogPage struct {
	Sequence int64                  `bson:"seq"`      // The number given to the newest entry (0 = nothing ever appended)
	Earliest int64                  `bson:"earliest"` // The number of the oldest retained entry (0 = the log is empty)
	Entries  []NotificationLogEntry `bson:"entries"`  // Entries numbered above the reader's offset, oldest first, at most the page's limit
}
