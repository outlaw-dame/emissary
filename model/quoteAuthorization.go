package model

import (
	"github.com/benpate/data/journal"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// QuoteAuthorization is the FEP-044f approval "stamp" a local author grants: proof that they consented to one
// post (on another server, or this one) quoting one of their Streams.  It is served as JSON-LD at a stable
// public URL under the author's actor (QuoteAuthorization.URL) while it is live and the Stream still accepts
// quotes, and 404 otherwise.
//
// One live row exists per (StreamID, QuoteURI).  It is written only by an atomic upsert
// (queries.UpsertQuoteAuthorization), so a repeated or concurrent QuoteRequest for the same quote, on any
// number of servers, yields one stamp, and the same result URL is answered every time.  Revoking it
// soft-deletes it, so a later request for the same quote mints a new stamp with a new URL.
//
// RULE: A stamp never embeds the quote post or the quoted Stream (FEP-044f: "MUST NOT embed its
// interactingObject"), so it carries their ids and nothing else; no restricted content can reach it.
type QuoteAuthorization struct {
	QuoteAuthorizationID primitive.ObjectID `json:"quoteAuthorizationId" bson:"_id"`            // Unique ID of this stamp; its URL ends with it
	UserID               primitive.ObjectID `json:"userId"               bson:"userId"`         // The local author who consented (attributedTo)
	StreamID             primitive.ObjectID `json:"streamId"             bson:"streamId"`       // The quoted Stream
	TargetURL            string             `json:"targetUrl"            bson:"targetUrl"`      // The quoted Stream's ActivityPub id (interactionTarget), kept so the stamp is served without loading it
	QuoteURI             string             `json:"quoteUri"             bson:"quoteUri"`       // The quote post's id (interactingObject)
	QuoterActorID        string             `json:"quoterActorId"        bson:"quoterActorId"`  // The quote post's author, who asked, and who is told about a revocation
	QuoterOrigin         string             `json:"quoterOrigin"         bson:"quoterOrigin"`   // The quoter's host (uri.Host), which a DOMAIN block revokes by
	RequestID            string             `json:"requestId"            bson:"requestId"`      // The id of the QuoteRequest that created this stamp (empty for a dd4b share)
	QuoteIsPublic        bool               `json:"quoteIsPublic"        bson:"quoteIsPublic"`  // The quote post was public or unlisted when it was approved, so anyone who can see the Stream may see it listed.  FALSE hides it from everyone but the author (build.Stream.Quotes).
	Kind                 string             `json:"kind"                 bson:"kind,omitempty"` // QuoteKindFEP044f (a stamp, served and revoked with a Delete) or QuoteKindFEP_dd4b (an Announce with commentary, consented to by its place in the Stream's shares collection)
	Counted              bool               `json:"counted"              bson:"counted"`        // The quote is counted in Stream.quoteCount.  Claimed with a conditional update before each +1 or -1, so a retry never counts it twice or loses it.
	Notified             bool               `json:"notified"             bson:"notified"`       // The quoted author was sent the QUOTE notification.  Claimed the same way, so a retry sends it once.
	Finished             bool               `json:"finished"             bson:"finished"`       // Set at revocation to FALSE, and to TRUE by the last step of finishing it (uncount, shares, newsfeed, Delete).  A revoked row that is still FALSE is picked up and finished again.

	journal.Journal `json:"-" bson:",inline"`
}

// QuoteKindFEP044f marks a consent given by a FEP-044f stamp, answering a QuoteRequest.  It is the default, so
// rows written before the field existed read as stamps.
const QuoteKindFEP044f = ""

// QuoteKindFEP_dd4b marks a consent given to an FEP-dd4b quote (an Announce with commentary) by recording the
// Announce in the Stream's shares collection.  Its row is never served as a stamp, and revoking it takes the
// Announce out of the collection instead of sending a Delete.
const QuoteKindFEP_dd4b = "dd4b"

// Names of the flags on a QuoteAuthorization that are claimed with a conditional update (queries.QuoteAuthorizationClaim)
const (
	QuoteFlagCounted  = "counted"
	QuoteFlagNotified = "notified"
	QuoteFlagFinished = "finished"
)

// NewQuoteAuthorization returns a fully initialized QuoteAuthorization
func NewQuoteAuthorization() QuoteAuthorization {
	return QuoteAuthorization{
		QuoteAuthorizationID: primitive.NewObjectID(),
	}
}

// QuoteAuthorizationFields returns the database fields required to populate a QuoteAuthorization
func QuoteAuthorizationFields() []string {
	return []string{"_id", "userId", "streamId", "targetUrl", "quoteUri", "quoterActorId", "quoterOrigin", "requestId", "quoteIsPublic", "kind", "counted", "notified", "finished", "createDate", "deleteDate"}
}

// Fields returns the database fields required to populate a QuoteAuthorization
func (authorization QuoteAuthorization) Fields() []string {
	return QuoteAuthorizationFields()
}

// ID returns the primary key of this QuoteAuthorization, as a string
func (authorization QuoteAuthorization) ID() string {
	return authorization.QuoteAuthorizationID.Hex()
}

// URL returns this stamp's public URL, under the actor of the author who granted it
func (authorization QuoteAuthorization) URL(userActorURL string) string {
	if userActorURL == "" {
		return ""
	}
	return userActorURL + "/pub/quoteAuthorizations/" + authorization.QuoteAuthorizationID.Hex()
}

// QuoteAuthorizationContext is the @context of the stamp and of the FEP-044f activities this server sends:
// ActivityStreams, GoToSocial's terms (interactionPolicy, interactingObject, interactionTarget), and
// FEP-044f's own (quote, quoteAuthorization, QuoteRequest, QuoteAuthorization).
func QuoteAuthorizationContext() []any {
	return []any{vocab.ContextTypeActivityStreams, vocab.ContextTypeGoToSocial, vocab.ContextTypeQuotePosts}
}

// JSONLD returns the stamp as FEP-044f describes it.  The same document (without its @context) is the
// object of the Delete that revokes it.  It names the quote and the quoted Stream by id only.
func (authorization QuoteAuthorization) JSONLD(userActorURL string) mapof.Any {
	return mapof.Any{
		vocab.AtContext:                 QuoteAuthorizationContext(),
		vocab.PropertyID:                authorization.URL(userActorURL),
		vocab.PropertyType:              vocab.ObjectTypeQuoteAuthorization,
		vocab.PropertyAttributedTo:      userActorURL,
		vocab.PropertyInteractingObject: authorization.QuoteURI,
		vocab.PropertyInteractionTarget: authorization.TargetURL,
	}
}
