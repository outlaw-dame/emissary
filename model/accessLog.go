package model

import "go.mongodb.org/mongo-driver/bson/primitive"

// AccessLog is one Identity's durable access stream: a counter and the newest entries, each numbered
// with the counter's value when it was appended. An entry means "what this Identity may read changed",
// so a page showing a paywall can reload when a purchase lands, from any server. It is stored as one
// document per Identity (collection "AccessLog", keyed by the IdentityID) so that the database alone
// orders appends. See queries/accessLog.go and handler/stream_access.go.
type AccessLog struct {
	IdentityID primitive.ObjectID `bson:"_id"`     // The Identity whose access changed
	Sequence   int64              `bson:"seq"`     // The number given to the newest entry (0 = nothing ever appended)
	Entries    []AccessLogEntry   `bson:"entries"` // The newest entries, oldest first, numbered without gaps
}

// AccessLogEntry is one entry in an AccessLog. It says only that access changed, and when: never
// which Circle or Product, so the stream reveals nothing a reader could not learn by reloading.
type AccessLogEntry struct {
	Sequence   int64 `bson:"seq"`        // This entry's number in the log, from 1
	CreateDate int64 `bson:"createDate"` // Unix milliseconds when the entry was appended
}

// AccessLogPage is what a reader at one offset needs from an AccessLog. It is computed by a projection
// (queries.LoadAccessLogAfter) and never stored.
type AccessLogPage struct {
	Sequence int64            `bson:"seq"`      // The number given to the newest entry (0 = nothing ever appended)
	Earliest int64            `bson:"earliest"` // The number of the oldest retained entry (0 = the log is empty)
	Entries  []AccessLogEntry `bson:"entries"`  // Entries numbered above the reader's offset, oldest first, at most the page's limit
}
