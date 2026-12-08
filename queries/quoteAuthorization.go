package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/uri"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// QuoteAuthorizationGrant describes one stamp to upsert
type QuoteAuthorizationGrant struct {
	UserID        primitive.ObjectID // The local author who consents
	StreamID      primitive.ObjectID // The quoted Stream
	TargetURL     string             // The quoted Stream's ActivityPub id
	QuoteURI      string             // The quote post's id
	QuoterActorID string             // The quote post's author
	RequestID     string             // The QuoteRequest's id (empty for a dd4b share)
	QuoteIsPublic bool               // The quote post is public or unlisted, so it may be listed to anyone who can see the Stream
	Kind          string             // model.QuoteKindFEP044f or model.QuoteKindFEP_dd4b
}

// UpsertQuoteAuthorization returns the live QuoteAuthorization for one quote of one Stream, creating it when
// there is none, and reports whether this call inserted it.  It is one atomic upsert on (streamId, quoteUri)
// among live rows, so a repeated QuoteRequest, or two arriving at two servers at once, leave one stamp and every
// caller receives the same one.  The unique index idx_QuoteAuthorization_Stream_Quote refuses a second insert
// when two upserts race past each other; the loser then reads the winner's row, and reports it as not inserted.
func UpsertQuoteAuthorization(ctx context.Context, collection data.Collection, grant QuoteAuthorizationGrant, nowMillis int64) (model.QuoteAuthorization, bool, error) {

	const location = "queries.UpsertQuoteAuthorization"

	result := model.NewQuoteAuthorization()
	mintedID := result.QuoteAuthorizationID
	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return result, false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{
		"streamId":   grant.StreamID,
		"quoteUri":   grant.QuoteURI,
		"deleteDate": 0,
	}

	update := bson.M{
		"$setOnInsert": bson.M{
			"_id":           mintedID,
			"userId":        grant.UserID,
			"targetUrl":     grant.TargetURL,
			"quoterActorId": grant.QuoterActorID,
			"quoterOrigin":  uri.Host(grant.QuoterActorID),
			"requestId":     grant.RequestID,
			"quoteIsPublic": grant.QuoteIsPublic,
			"kind":          grant.Kind,
			"counted":       false,
			"notified":      false,
			"createDate":    nowMillis,
			"updateDate":    nowMillis,
			"signature":     0,
		},
	}

	upsert := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	err := mongoCollection.FindOneAndUpdate(ctx, filter, update, upsert).Decode(&result)

	if err == nil {
		// The row carries the _id this call minted only when this call inserted it
		return result, result.QuoteAuthorizationID == mintedID, nil
	}

	// RULE: Two upserts that both missed the row both insert, and the unique index refuses the second.  The
	// row the winner inserted is the answer for both, and only the winner inserted it.
	if mongo.IsDuplicateKeyError(err) {
		if err := mongoCollection.FindOne(ctx, filter).Decode(&result); err != nil {
			return result, false, derp.Wrap(err, location, "Reading the QuoteAuthorization another writer inserted", grant.StreamID)
		}
		return result, false, nil
	}

	return result, false, derp.Wrap(err, location, "Upserting QuoteAuthorization", grant.StreamID)
}

// QuoteAuthorizationRevoke soft-deletes one live stamp, and marks its revocation as not finished yet, so the
// effects that make it reach anyone can be repeated until they all succeed (see QuoteAuthorizationClaim).  A
// stamp that is already revoked is left as it is, so it is safe to call again.
func QuoteAuthorizationRevoke(ctx context.Context, collection data.Collection, quoteAuthorizationID primitive.ObjectID, nowMillis int64) error {

	const location = "queries.QuoteAuthorizationRevoke"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	_, err := mongoCollection.UpdateOne(ctx,
		bson.M{"_id": quoteAuthorizationID, "deleteDate": 0},
		bson.M{"$set": bson.M{"deleteDate": nowMillis, "updateDate": nowMillis, "finished": false}},
	)

	if err != nil {
		return derp.Wrap(err, location, "Revoking QuoteAuthorization", quoteAuthorizationID)
	}

	return nil
}

// QuoteAuthorizationClaim sets one of a stamp's flags (model.QuoteFlag*) to `value` with one conditional update,
// live or revoked, and returns TRUE only for the call that changed it.  A step that must happen exactly once
// (a count, a notification, the Delete) is done by the caller that claims it, and given back (claimed the other
// way) when the step fails, so a retry does it again.
func QuoteAuthorizationClaim(ctx context.Context, collection data.Collection, quoteAuthorizationID primitive.ObjectID, flag string, value bool) (bool, error) {

	const location = "queries.QuoteAuthorizationClaim"

	switch flag {
	case model.QuoteFlagCounted, model.QuoteFlagNotified, model.QuoteFlagFinished:
	default:
		return false, derp.Internal(location, "Unknown flag", flag)
	}

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	// A row written before the flag existed has no value, which counts as FALSE
	current := bson.M{"$ne": true}

	if !value {
		current = bson.M{"$eq": true}
	}

	result, err := mongoCollection.UpdateOne(ctx,
		bson.M{"_id": quoteAuthorizationID, flag: current},
		bson.M{"$set": bson.M{flag: value}},
	)

	if err != nil {
		return false, derp.Wrap(err, location, "Claiming QuoteAuthorization flag", quoteAuthorizationID, flag)
	}

	return result.ModifiedCount == 1, nil
}

// StreamIncrementQuoteCount adds `delta` to a Stream's quoteCount with one atomic update, never below zero.  The
// QuoteAuthorization service calls it only from the one writer that inserted or revoked a stamp, so the count
// follows the live stamps on every server.
func StreamIncrementQuoteCount(ctx context.Context, collection data.Collection, streamID primitive.ObjectID, delta int) error {

	const location = "queries.StreamIncrementQuoteCount"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{"_id": streamID}

	// RULE: A decrement never takes the count below zero, whatever an older row holds
	if delta < 0 {
		filter["quoteCount"] = bson.M{"$gte": -delta}
	}

	if _, err := mongoCollection.UpdateOne(ctx, filter, bson.M{"$inc": bson.M{"quoteCount": delta}}); err != nil {
		return derp.Wrap(err, location, "Updating quoteCount", streamID)
	}

	return nil
}
