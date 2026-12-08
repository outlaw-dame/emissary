package model

import "go.mongodb.org/mongo-driver/bson/primitive"

// ConversationLog is one User's durable conversation stream: a counter and the newest entries, each numbered
// with the counter's value when it was appended. An entry means "this User's direct messages changed" (one
// arrived, one was sent or edited, a thread was read, or a message was retracted), so an open conversation
// view can refresh, from any server. It never says which thread, who sent it, or what it said. It is stored
// as one document per User (collection "ConversationLog", keyed by the UserID) so that the database alone
// orders appends. See queries/conversationLog.go and handler/stream_conversations.go.
type ConversationLog struct {
	UserID   primitive.ObjectID     `bson:"_id"`     // The User whose conversations changed
	Sequence int64                  `bson:"seq"`     // The number given to the newest entry (0 = nothing ever appended)
	Entries  []ConversationLogEntry `bson:"entries"` // The newest entries, oldest first, numbered without gaps
}

// ConversationLogEntry is one entry in a ConversationLog. It has exactly the shape of an AccessLogEntry (a
// number and a date), so the two share the code that serves them.
type ConversationLogEntry = AccessLogEntry

// ConversationLogPage is what a reader at one offset needs from a ConversationLog. It is computed by a
// projection (queries.LoadConversationLogAfter) and never stored.
type ConversationLogPage = AccessLogPage
