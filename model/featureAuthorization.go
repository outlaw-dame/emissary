package model

import (
	"github.com/benpate/data/journal"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// FeatureAuthorization is the FEP-7aa9 "stamp" a local User grants: proof that the User consented to being
// featured in one FeaturedCollection, kept on another server (or this one).  It is served as JSON-LD at a
// stable public URL under the User's actor (User.ActivityPubFeatureAuthorizationURL) until it is revoked, and
// 404 afterwards.
//
// One live row exists per (UserID, CollectionID, RequesterActorID).  It is written only by an atomic upsert
// (queries.UpsertFeatureAuthorization), so a repeated or concurrent FeatureRequest for the same collection from
// the same requester yields one stamp, and the same result URL is answered every time.  The requester is part of
// the key because a collection is only checked to be on the requester's origin: two actors on one server may ask
// for the same collection, and each stamp's revocation is sent to its own requester.  Revoking it soft-deletes it, so a later
// request for the same collection mints a new stamp with a new URL.
type FeatureAuthorization struct {
	FeatureAuthorizationID primitive.ObjectID `json:"featureAuthorizationId" bson:"_id"`              // Unique ID of this stamp; its URL ends with it
	UserID                 primitive.ObjectID `json:"userId"                 bson:"userId"`           // The local User who consented (interactionTarget)
	CollectionID           string             `json:"collectionId"           bson:"collectionId"`     // The FeaturedCollection's id (interactingObject)
	RequesterActorID       string             `json:"requesterActorId"       bson:"requesterActorId"` // The actor that asked (the collection's owner), who is told about a revocation
	RequesterOrigin        string             `json:"requesterOrigin"        bson:"requesterOrigin"`  // The requester's origin (uri.Host), which FeatureAuthorizationMaxPerOrigin counts by
	RequestID              string             `json:"requestId"              bson:"requestId"`        // The id of the FeatureRequest that created this stamp

	journal.Journal `json:"-" bson:",inline"`
}

// NewFeatureAuthorization returns a fully initialized FeatureAuthorization
func NewFeatureAuthorization() FeatureAuthorization {
	return FeatureAuthorization{
		FeatureAuthorizationID: primitive.NewObjectID(),
	}
}

// FeatureAuthorizationFields returns the database fields required to populate a FeatureAuthorization
func FeatureAuthorizationFields() []string {
	return []string{"_id", "userId", "collectionId", "requesterActorId", "requesterOrigin", "requestId", "createDate", "deleteDate"}
}

// Fields returns the database fields required to populate a FeatureAuthorization
func (authorization FeatureAuthorization) Fields() []string {
	return FeatureAuthorizationFields()
}

// ID returns the primary key of this FeatureAuthorization, as a string
func (authorization FeatureAuthorization) ID() string {
	return authorization.FeatureAuthorizationID.Hex()
}

// URL returns this stamp's public URL, under the actor of the User who granted it
func (authorization FeatureAuthorization) URL(userActorURL string) string {
	if userActorURL == "" {
		return ""
	}
	return userActorURL + "/pub/featureAuthorizations/" + authorization.FeatureAuthorizationID.Hex()
}

// JSONLD returns the stamp as FEP-7aa9 describes it.  The same document is embedded as the object of the
// Delete that revokes it.
func (authorization FeatureAuthorization) JSONLD(userActorURL string) mapof.Any {
	return mapof.Any{
		vocab.AtContext:           []any{vocab.ContextTypeActivityStreams, vocab.ContextTypeGoToSocial, ContextFeaturedCollections},
		vocab.PropertyID:          authorization.URL(userActorURL),
		vocab.PropertyType:        ObjectTypeFeatureAuthorization,
		PropertyInteractingObject: authorization.CollectionID,
		PropertyInteractionTarget: userActorURL,
	}
}
