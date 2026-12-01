package model

import (
	"github.com/benpate/data/journal"
	"github.com/benpate/rosetta/schema"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RelaySubscriptionKindTag subscribes to a relay's hashtag actor (buzzrelay's /tag/{tag})
const RelaySubscriptionKindTag = "TAG"

// RelaySubscriptionKindInstance subscribes to a relay's instance actor (buzzrelay's /instance/{host}).
// Nothing creates one yet; the kind exists so instance follows can reuse this machinery.
const RelaySubscriptionKindInstance = "INSTANCE"

// RelaySubscriptionStatePending means a Follow was sent and its Accept has not arrived
const RelaySubscriptionStatePending = "PENDING"

// RelaySubscriptionStateActive means the relay accepted the Follow (or has delivered through it)
const RelaySubscriptionStateActive = "ACTIVE"

// RelaySubscriptionStateInactive means nobody needs the subscription, and an Undo was sent
const RelaySubscriptionStateInactive = "INACTIVE"

// RelaySubscription is the domain's own follow of one relay actor, shared by every local User who
// wants what that actor relays.  It belongs to the domain (it is sent by the @application actor),
// never to a User, so no User ever sees a relay in their following list.  Demand is never counted
// on this record: the RelaySubscription-Sync task counts the live TagFollow rows each time it runs,
// so there is no counter for two servers to drift apart.  Rows are never deleted; an unwanted
// subscription is kept as INACTIVE so the next follower reuses its _id.
type RelaySubscription struct {
	RelaySubscriptionID primitive.ObjectID `json:"relaySubscriptionId" bson:"_id"`              // Unique ID of this subscription
	RelayHost           string             `json:"relayHost"           bson:"relayHost"`        // Hostname of the relay (e.g. "relay.fedi.buzz")
	Kind                string             `json:"kind"                bson:"kind"`             // TAG or INSTANCE
	Value               string             `json:"value"               bson:"value"`            // Normalized tag, or instance hostname
	RelayActorID        string             `json:"relayActorId"        bson:"relayActorId"`     // Canonical id of the relay actor, as its own GET returned it
	FollowActivityID    string             `json:"followActivityId"    bson:"followActivityId"` // id of the Follow we sent; an Accept names it
	StateID             string             `json:"stateId"             bson:"stateId"`          // PENDING, ACTIVE, or INACTIVE
	FirstSentDate       int64              `json:"firstSentDate"       bson:"firstSentDate"`    // Unix seconds the current Follow was first sent; bounds re-sends
	LastSentDate        int64              `json:"lastSentDate"        bson:"lastSentDate"`     // Unix seconds a Follow (or Undo) was last sent
	AcceptedDate        int64              `json:"acceptedDate"        bson:"acceptedDate"`     // Unix seconds the relay accepted the current Follow, or zero

	journal.Journal `json:"-" bson:",inline"`
}

// NewRelaySubscription returns a fully initialized RelaySubscription
func NewRelaySubscription() RelaySubscription {
	return RelaySubscription{
		RelaySubscriptionID: primitive.NewObjectID(),
		StateID:             RelaySubscriptionStateInactive,
	}
}

// ID returns the primary key of this RelaySubscription, as a string
func (subscription RelaySubscription) ID() string {
	return subscription.RelaySubscriptionID.Hex()
}

// IsWanted returns TRUE if a Follow is out (PENDING) or accepted (ACTIVE)
func (subscription RelaySubscription) IsWanted() bool {
	return (subscription.StateID == RelaySubscriptionStatePending) || (subscription.StateID == RelaySubscriptionStateActive)
}

/******************************************
 * Schema
 ******************************************/

// RelaySubscriptionSchema returns the rosetta schema that describes a RelaySubscription
func RelaySubscriptionSchema() schema.Element {
	return schema.Object{
		Properties: schema.ElementMap{
			"relaySubscriptionId": schema.String{Format: "objectId"},
			"relayHost":           schema.String{Format: "unsafe-any", Required: true, MaxLength: 256},
			"kind":                schema.String{Enum: []string{RelaySubscriptionKindTag, RelaySubscriptionKindInstance}, Required: true},
			"value":               schema.String{Format: "unsafe-any", Required: true, MaxLength: 512},
			"relayActorId":        schema.String{Format: "unsafe-any", MaxLength: 2048},
			"followActivityId":    schema.String{Format: "unsafe-any", MaxLength: 2048},
			"stateId":             schema.String{Enum: []string{RelaySubscriptionStatePending, RelaySubscriptionStateActive, RelaySubscriptionStateInactive}, Required: true},
		},
	}
}

// GetPointer returns a pointer to the named property. Implements schema.PointerGetter.
func (subscription *RelaySubscription) GetPointer(name string) (any, bool) {

	switch name {

	case "relayHost":
		return &subscription.RelayHost, true

	case "kind":
		return &subscription.Kind, true

	case "value":
		return &subscription.Value, true

	case "relayActorId":
		return &subscription.RelayActorID, true

	case "followActivityId":
		return &subscription.FollowActivityID, true

	case "stateId":
		return &subscription.StateID, true
	}

	return nil, false
}

// GetStringOK returns the named property. Implements schema.StringGetter.
func (subscription *RelaySubscription) GetStringOK(name string) (string, bool) {

	switch name {

	case "relaySubscriptionId":
		return subscription.RelaySubscriptionID.Hex(), true
	}

	return "", false
}

// SetString writes the named property. Implements schema.StringSetter.
func (subscription *RelaySubscription) SetString(name string, value string) bool {

	switch name {

	case "relaySubscriptionId":
		if objectID, err := primitive.ObjectIDFromHex(value); err == nil {
			subscription.RelaySubscriptionID = objectID
			return true
		}
	}

	return false
}
