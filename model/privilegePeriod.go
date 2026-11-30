package model

import (
	"github.com/EmissarySocial/emissary/tools/id"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// PrivilegePeriod records one span of time during which a purchased Privilege was active.
// It outlives the Privilege: a Privilege is deleted when its subscription lapses, and the
// nightly recycle purges deleted Privileges after 30 days, but a PrivilegePeriod is never
// recycled.  It is what lets a former subscriber keep everything that was published while
// they were paying ("yours to keep").  See queries/privilegePeriod.go.
type PrivilegePeriod struct {
	PrivilegePeriodID primitive.ObjectID `json:"privilegePeriodId" bson:"_id"`             // Unique identifier for this period
	PrivilegeID       primitive.ObjectID `json:"privilegeId"       bson:"privilegeId"`     // The Privilege that was active
	UserID            primitive.ObjectID `json:"userId"            bson:"userId"`          // The User who sold the Privilege
	IdentityID        primitive.ObjectID `json:"identityId"        bson:"identityId"`      // The Identity that held the Privilege (zero until one is matched)
	IdentifierType    string             `json:"identifierType"    bson:"identifierType"`  // Type of the identifier the Privilege was bound to (EMAIL, ACTIVITYPUB, WEBFINGER)
	IdentifierValue   string             `json:"identifierValue"   bson:"identifierValue"` // Value of the identifier the Privilege was bound to
	Grants            id.Slice           `json:"grants"            bson:"grants"`          // Every CircleID and ProductID the Privilege granted during this period
	StartDate         int64              `json:"startDate"         bson:"startDate"`       // Unix epoch (milliseconds) when the period began
	EndDate           int64              `json:"endDate"           bson:"endDate"`         // Unix epoch (milliseconds) when the period ended (0 = still active)
}

// NewPrivilegePeriod returns a fully initialized PrivilegePeriod
func NewPrivilegePeriod() PrivilegePeriod {
	return PrivilegePeriod{
		PrivilegePeriodID: primitive.NewObjectID(),
		Grants:            id.NewSlice(),
	}
}

// ID returns the primary key of this PrivilegePeriod, as a string
func (period PrivilegePeriod) ID() string {
	return period.PrivilegePeriodID.Hex()
}

// IsActive returns TRUE if this period has not ended
func (period PrivilegePeriod) IsActive() bool {
	return period.EndDate == 0
}

// Covers returns TRUE if something published at `publishDate` (Unix epoch, SECONDS, as
// Stream.PublishDate stores it) falls inside this period.  The start is inclusive and the end
// is exclusive, so a post published at the instant a subscription lapsed is not kept.
func (period PrivilegePeriod) Covers(publishDate int64) bool {

	// RULE: Zero is "not published" and math.MaxInt64 is "not scheduled": neither is ever kept
	if publishDate <= 0 || publishDate > maxPublishSeconds {
		return false
	}

	publishMillis := publishDate * 1000

	if publishMillis < period.StartDate {
		return false
	}

	if period.EndDate > 0 && publishMillis >= period.EndDate {
		return false
	}

	return true
}

// Grant returns TRUE if this period granted any of the provided Circle or Product IDs
func (period PrivilegePeriod) Grant(privilegeIDs ...primitive.ObjectID) bool {
	return period.Grants.ContainsAny(privilegeIDs...)
}

// maxPublishSeconds is the largest publish date (in seconds) that can be converted to
// milliseconds without overflowing an int64.  Anything later is a sentinel, not a date.
const maxPublishSeconds = int64(9223372036854775807) / 1000
