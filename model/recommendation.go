package model

import (
	"strings"
	"unicode/utf8"

	"github.com/benpate/data/journal"
	"github.com/benpate/rosetta/html"
	"github.com/benpate/rosetta/schema"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RecommendationNoteMaxLength is the longest note (in characters) an owner may write about a recommendation
const RecommendationNoteMaxLength = 500

// RecommendsNameMaxLength is the longest name (in characters) a publication may give its Recommends list
const RecommendsNameMaxLength = 100

// RecommendsSummaryMaxLength is the longest description (in characters) of a publication's Recommends list
const RecommendsSummaryMaxLength = 500

// RecommendsTopicMaxLength is the longest topic (in characters) a publication may give its Recommends list.  It
// is one hashtag, so Mastodon's own limit on a hashtag's name applies.
const RecommendsTopicMaxLength = 100

// Recommendation is one row in a publication's Recommends list: another account that the publication
// recommends to its readers, with an optional note saying why.  Each publication keeps one list, made of its
// live Recommendation rows (in Rank order); the list's name and description live on the owner's User record
// (RecommendsName, RecommendsSummary).
//
// A recommended account may remove itself from a list (RemovedDate).  The row is kept, so the owner still sees
// that it happened and cannot add the account again; nobody else ever sees a removed row.
type Recommendation struct {
	RecommendationID primitive.ObjectID `json:"recommendationId" bson:"_id"`            // Unique ID of this Recommendation
	UserID           primitive.ObjectID `json:"userId"           bson:"userId"`         // The publication (local User) whose list this row belongs to
	ActorID          string             `json:"actorId"          bson:"actorId"`        // The recommended account's ActivityPub actor id: a local User's ActivityPubURL(), or a remote actor
	Note             string             `json:"note"             bson:"note,omitempty"` // Why the owner recommends it.  Plain text, at most RecommendationNoteMaxLength characters
	Rank             int                `json:"rank"             bson:"rank"`           // The owner's order: lowest first, ties broken by ID
	RemovedDate      int64              `json:"removedDate"      bson:"removedDate"`    // Unix epoch SECONDS when the recommended account removed itself; 0 otherwise

	// FEP-7aa9 consent.  A row is federated as a FeaturedItem only while FeatureState is AUTHORIZED and
	// FeatureAuthorization holds the stamp's URL.  See "A Recommends list federates only what was authorized"
	// in service/AGENTS.md.
	FeatureRequestID     string `json:"featureRequestId"     bson:"featureRequestId,omitempty"`     // The id of the FeatureRequest sent to a remote account; an Accept or Reject must name it
	FeatureAuthorization string `json:"featureAuthorization" bson:"featureAuthorization,omitempty"` // The URL of the account's verified FeatureAuthorization (a local stamp for a local account)
	FeatureState         string `json:"featureState"         bson:"featureState,omitempty"`         // FeatureState* constant: "" (never asked), PENDING, AUTHORIZED, or REFUSED

	journal.Journal `json:"-" bson:",inline"`
}

// RecommendationItem is a row of a Recommends list as it is shown: the row, what the database knows about the
// recommended account (its name and avatar), and why the row may be hidden.  Only the list's owner is ever
// given a hidden or unverified row; everyone else never receives one.
type RecommendationItem struct {
	Recommendation
	IsOptedOut     bool   // The recommended account refuses to be recommended (by anyone): a local User who turned off "Let publications recommend me" or is no longer public, or a remote account whose stored profile refuses
	IsIneligible   bool   // The recommended account can no longer be recommended: a local User who is no longer a publication, has moved, or no longer exists, or a remote account that is gone or has moved
	IsNotIndexable bool   // The recommended account is a local User who does not let search engines index their profile (`isIndexable` off), the same refusal a remote account makes by publishing `indexable: false`
	IsUnverified   bool   // A remote account whose own actor document has not been read yet, so its refusal, if any, is not known
	ActorName      string // The recommended account's display name, as stored here; empty when unknown
	ActorIconURL   string // The recommended account's avatar, as stored here; empty when unknown
}

// IsHidden returns TRUE when nobody but the list's owner may see this row, for a reason the owner should be
// shown: the account removed itself, refuses, or is no longer eligible
func (item RecommendationItem) IsHidden() bool {
	return item.IsRemoved() || item.IsOptedOut || item.IsNotIndexable || item.IsIneligible
}

// HiddenReason returns the sentence that tells the list's owner why this row is hidden from everyone else, or
// "" when it is not hidden.  Only the owner is given a hidden row, so only the owner is ever shown this.
func (item RecommendationItem) HiddenReason() string {

	switch {

	case item.IsRemoved():
		return "This account took itself off your list."

	case item.IsNotIndexable:
		return "This account is not included in search engines, so it is not listed. It will appear again if they turn that on."

	case item.IsOptedOut:
		return "This account does not want to be recommended."

	case item.IsIneligible:
		return "This account can no longer be recommended."
	}

	return ""
}

// IsVisibleToOthers returns TRUE when a viewer other than the list's owner may see this row.  An unverified row
// is not hidden from the owner (nothing is wrong with it yet), but nobody else sees it until its consent is
// known.
func (item RecommendationItem) IsVisibleToOthers() bool {
	return !item.IsHidden() && !item.IsUnverified
}

// NewRecommendation returns a fully initialized Recommendation
func NewRecommendation() Recommendation {
	return Recommendation{
		RecommendationID: primitive.NewObjectID(),
	}
}

// RecommendationFields returns the database fields required to populate a Recommendation
func RecommendationFields() []string {
	return []string{"_id", "userId", "actorId", "note", "rank", "removedDate", "featureRequestId", "featureAuthorization", "featureState", "createDate"}
}

// Fields returns the database fields required to populate a Recommendation
func (recommendation Recommendation) Fields() []string {
	return RecommendationFields()
}

// ID returns the primary key of this Recommendation, as a string
func (recommendation Recommendation) ID() string {
	return recommendation.RecommendationID.Hex()
}

// IsRemoved returns TRUE when the recommended account removed itself from this list
func (recommendation Recommendation) IsRemoved() bool {
	return recommendation.RemovedDate > 0
}

// IsFeatureAuthorized returns TRUE when the recommended account consented to being featured, and the row is
// federated as a FeaturedItem
func (recommendation Recommendation) IsFeatureAuthorized() bool {
	return (recommendation.FeatureState == FeatureStateAuthorized) && (recommendation.FeatureAuthorization != "")
}

// IsFeaturePending returns TRUE while a FeatureRequest awaits an answer ("Asked for consent")
func (recommendation Recommendation) IsFeaturePending() bool {
	return recommendation.FeatureState == FeatureStatePending
}

// IsFeatureRefused returns TRUE when the account declined or revoked its consent ("Declined")
func (recommendation Recommendation) IsFeatureRefused() bool {
	return recommendation.FeatureState == FeatureStateRefused
}

// NormalizeRecommendationText returns plain text for a note or a list description: tags are stripped,
// surrounding whitespace is trimmed, and the result is cut to `maxLength` characters (never mid-rune).
func NormalizeRecommendationText(value string, maxLength int) string {

	value = strings.TrimSpace(html.RemoveTags(value))

	if utf8.RuneCountInString(value) <= maxLength {
		return value
	}

	runes := []rune(value)
	return strings.TrimSpace(string(runes[:maxLength]))
}

/******************************************
 * Schema
 ******************************************/

// RecommendationSchema returns the rosetta schema that describes a Recommendation
func RecommendationSchema() schema.Element {
	return schema.Object{
		Properties: schema.ElementMap{
			"recommendationId":     schema.String{Format: "objectId"},
			"userId":               schema.String{Format: "objectId", Required: true},
			"actorId":              schema.String{Format: "url", Required: true, MaxLength: 2048},
			"note":                 schema.String{Format: "text", MaxLength: RecommendationNoteMaxLength},
			"rank":                 schema.Integer{},
			"removedDate":          schema.Integer{BitSize: 64},
			"featureRequestId":     schema.String{Format: "url", MaxLength: 2048},
			"featureAuthorization": schema.String{Format: "url", MaxLength: 2048},
			"featureState":         schema.String{Enum: []string{FeatureStateNone, FeatureStatePending, FeatureStateAuthorized, FeatureStateRefused}},
		},
	}
}

// GetPointer returns a pointer to the named property. Implements schema.PointerGetter.
func (recommendation *Recommendation) GetPointer(name string) (any, bool) {

	switch name {

	case "actorId":
		return &recommendation.ActorID, true

	case "note":
		return &recommendation.Note, true

	case "rank":
		return &recommendation.Rank, true

	case "removedDate":
		return &recommendation.RemovedDate, true

	case "featureRequestId":
		return &recommendation.FeatureRequestID, true

	case "featureAuthorization":
		return &recommendation.FeatureAuthorization, true

	case "featureState":
		return &recommendation.FeatureState, true
	}

	return nil, false
}

// GetStringOK returns the named property. Implements schema.StringGetter.
func (recommendation *Recommendation) GetStringOK(name string) (string, bool) {

	switch name {

	case "recommendationId":
		return recommendation.RecommendationID.Hex(), true

	case "userId":
		return recommendation.UserID.Hex(), true
	}

	return "", false
}

// SetString writes the named property. Implements schema.StringSetter.
func (recommendation *Recommendation) SetString(name string, value string) bool {

	switch name {

	case "recommendationId":
		if objectID, err := primitive.ObjectIDFromHex(value); err == nil {
			recommendation.RecommendationID = objectID
			return true
		}

	case "userId":
		if objectID, err := primitive.ObjectIDFromHex(value); err == nil {
			recommendation.UserID = objectID
			return true
		}
	}

	return false
}
