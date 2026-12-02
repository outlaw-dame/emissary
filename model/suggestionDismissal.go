package model

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SuggestionDismissal records that a User asked never to be suggested an account again (Mastodon's
// DELETE /api/v1/suggestions/:account_id).  There is at most one per User per account, which the unique
// index idx_SuggestionDismissal_User_Actor enforces, and rows are only ever inserted (by one upsert) or
// hard-deleted with their User, so the struct carries no journal.
type SuggestionDismissal struct {
	SuggestionDismissalID primitive.ObjectID `json:"suggestionDismissalId" bson:"_id"`        // Unique ID of this SuggestionDismissal
	UserID                primitive.ObjectID `json:"userId"                bson:"userId"`     // The local User who dismissed the suggestion
	ActorID               string             `json:"actorId"               bson:"actorId"`    // The dismissed account's ActivityPub actor id
	CreateDate            int64              `json:"createDate"            bson:"createDate"` // Unix epoch MILLISECONDS when it was first dismissed
}

// SuggestionDismissalFields returns the database fields required to populate a SuggestionDismissal
func SuggestionDismissalFields() []string {
	return []string{"_id", "userId", "actorId", "createDate"}
}

// Fields returns the database fields required to populate a SuggestionDismissal
func (dismissal SuggestionDismissal) Fields() []string {
	return SuggestionDismissalFields()
}

// ID returns the primary key of this SuggestionDismissal, as a string
func (dismissal SuggestionDismissal) ID() string {
	return dismissal.SuggestionDismissalID.Hex()
}
