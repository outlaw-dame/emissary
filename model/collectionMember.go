package model

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Statuses of a CollectionMember
const (
	CollectionMemberStatusOK   = "OK"   // The member's outbox is read on schedule
	CollectionMemberStatusGone = "GONE" // The member's server said the account is gone (410), so it is not read again
)

// CollectionMember is the fetch state for one account that a saved Collection features.  It is kept per
// account, not per Collection or per saver, so an account that ten Users' saved Collections include has its
// outbox read once per cycle, no matter how many Collections or Users want it.
//
// Several servers share one database and any of them may run the task, so every change to a row is one
// atomic update, and the unique index idx_CollectionMember_Actor keeps one row per account.  The row is
// fetch bookkeeping only: no User's feed and no Collection depends on it, and a deleted row is recreated
// the next time the account is wanted.  Rows are hard-deleted, so the struct carries no journal.
type CollectionMember struct {
	CollectionMemberID primitive.ObjectID `json:"collectionMemberId" bson:"_id"`                       // Unique ID of this CollectionMember
	ActorID            string             `json:"actorId"            bson:"actorId"`                   // The account's actor id (a URL)
	Status             string             `json:"status"             bson:"status"`                    // One of the CollectionMemberStatus* values
	NextFetch          int64              `json:"nextFetch"          bson:"nextFetch"`                 // Unix epoch SECONDS before which the outbox is not read again
	Failures           int                `json:"failures"           bson:"failures"`                  // Reads that failed in a row; zero after one succeeds
	LastFetched        int64              `json:"lastFetched"        bson:"lastFetched,omitempty"`     // Unix epoch SECONDS of the last read that finished
	NewestPublished    int64              `json:"newestPublished"    bson:"newestPublished,omitempty"` // Unix epoch SECONDS of the newest post seen: the stop point for the next read
	NewestID           string             `json:"newestId"           bson:"newestId,omitempty"`        // Id of the newest post seen, to break a tie on NewestPublished
	LeaseUntil         int64              `json:"leaseUntil"         bson:"leaseUntil,omitempty"`      // Unix epoch SECONDS until which one server holds this row for a read
	LeaseOwner         string             `json:"leaseOwner"         bson:"leaseOwner,omitempty"`      // Token of the task that is reading the account; empty while the lease is only Index's claim to queue the task
	RewoundAt          int64              `json:"rewoundAt"          bson:"rewoundAt,omitempty"`       // Unix epoch SECONDS of the last rewind of the stop point.  A read finishes only if this is what it started with
	CreateDate         int64              `json:"createDate"         bson:"createDate"`                // Unix epoch SECONDS when the row was first made
}

// NewCollectionMember returns a CollectionMember for an account, ready to be read right away
func NewCollectionMember(actorID string) CollectionMember {
	return CollectionMember{
		CollectionMemberID: primitive.NewObjectID(),
		ActorID:            actorID,
		Status:             CollectionMemberStatusOK,
	}
}

// CollectionMemberFields returns the database fields required to populate a CollectionMember
func CollectionMemberFields() []string {
	return []string{"_id", "actorId", "status", "nextFetch", "failures", "lastFetched", "newestPublished", "newestId", "leaseUntil", "leaseOwner", "rewoundAt", "createDate"}
}

// Fields returns the database fields required to populate a CollectionMember
func (member CollectionMember) Fields() []string {
	return CollectionMemberFields()
}

// ID returns the primary key of this CollectionMember, as a string
func (member CollectionMember) ID() string {
	return member.CollectionMemberID.Hex()
}

// IsGone returns TRUE if the member's server said the account no longer exists
func (member CollectionMember) IsGone() bool {
	return member.Status == CollectionMemberStatusGone
}

// IsLeased returns TRUE if a server holds this row for a read at the given time (Unix seconds)
func (member CollectionMember) IsLeased(now int64) bool {
	return member.LeaseUntil > now
}

// IsDue returns TRUE if the member's outbox may be read at the given time (Unix seconds): it is not gone,
// not held by another server, and its backoff has passed.
func (member CollectionMember) IsDue(now int64) bool {
	return !member.IsGone() && !member.IsLeased(now) && (member.NextFetch <= now)
}
