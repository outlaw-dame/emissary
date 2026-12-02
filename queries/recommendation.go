package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Each write below changes only the fields it names, so an owner editing a note and the recommended account
// removing itself, on two servers at the same moment, both survive.  A whole-document save of a row loaded
// before the other write would undo it.

// RecommendationSetNote changes the note on one live row of an owner's list
func RecommendationSetNote(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, recommendationID primitive.ObjectID, note string, nowMillis int64) error {
	return RawUpdate(ctx, collection,
		exp.Equal("_id", recommendationID).AndEqual("userId", ownerID).AndEqual("deleteDate", 0),
		bson.M{"$set": bson.M{"note": note, "updateDate": nowMillis}},
	)
}

// RecommendationSetRank moves one live row of an owner's list to a new rank
func RecommendationSetRank(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, recommendationID primitive.ObjectID, rank int, nowMillis int64) error {
	return RawUpdate(ctx, collection,
		exp.Equal("_id", recommendationID).AndEqual("userId", ownerID).AndEqual("deleteDate", 0),
		bson.M{"$set": bson.M{"rank": rank, "updateDate": nowMillis}},
	)
}

// RecommendationMarkRemoved records that the recommended account removed itself from an owner's list.  It
// matches only a live row not already removed, so the first removal's date is the one kept.
func RecommendationMarkRemoved(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, actorID string, removedDate int64, nowMillis int64) error {
	return RawUpdate(ctx, collection,
		exp.Equal("userId", ownerID).AndEqual("actorId", actorID).AndEqual("deleteDate", 0).AndEqual("removedDate", 0),
		bson.M{"$set": bson.M{"removedDate": removedDate, "updateDate": nowMillis}},
	)
}

/******************************************
 * FEP-7aa9 consent on a row
 ******************************************/

// Each write below is one conditional update, matched on the request or authorization that caused it, so an
// answer that arrives twice, or late, or on two servers at once, changes a row at most once and never undoes
// a newer decision.  See "A Recommends list federates only what was authorized" in service/AGENTS.md.

// RecommendationSetFeatureAuthorized records a verified FeatureAuthorization on the row whose FeatureRequest it
// answers.  It matches only a live, pending row of the owner, for the account that was asked, with that very
// request id.  It returns TRUE when a row changed.
func RecommendationSetFeatureAuthorized(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, requestID string, actorID string, authorizationURL string, nowMillis int64) (bool, error) {
	return updateOne(ctx, collection, "queries.RecommendationSetFeatureAuthorized",
		bson.M{"userId": ownerID, "featureRequestId": requestID, "actorId": actorID, "featureState": model.FeatureStatePending, "removedDate": 0, "deleteDate": 0},
		bson.M{"$set": bson.M{"featureState": model.FeatureStateAuthorized, "featureAuthorization": authorizationURL, "updateDate": nowMillis}},
	)
}

// RecommendationSetFeatureRefused records a Reject of the row's FeatureRequest.  It matches only a pending row
// for the account that was asked, with that very request id.  It returns TRUE when a row changed.
func RecommendationSetFeatureRefused(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, requestID string, actorID string, nowMillis int64) (bool, error) {
	return updateOne(ctx, collection, "queries.RecommendationSetFeatureRefused",
		bson.M{"userId": ownerID, "featureRequestId": requestID, "actorId": actorID, "featureState": model.FeatureStatePending, "deleteDate": 0},
		bson.M{"$set": bson.M{"featureState": model.FeatureStateRefused, "updateDate": nowMillis}},
	)
}

// RecommendationRevokeFeature records that an account revoked the FeatureAuthorization it gave an owner's list:
// the authorization is cleared and the row is marked removed, as if the account had removed itself, so it can
// never be added to that list again.  A row already removed keeps its first removal date.  It returns TRUE when
// a row changed.
func RecommendationRevokeFeature(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, actorID string, authorizationURL string, removedDate int64, nowMillis int64) (bool, error) {

	const location = "queries.RecommendationRevokeFeature"

	filter := bson.M{"userId": ownerID, "actorId": actorID, "featureAuthorization": authorizationURL, "deleteDate": 0}

	// The first removal date wins: set it only where none is recorded
	changed, err := updateOne(ctx, collection, location,
		withField(filter, "removedDate", 0),
		bson.M{"$set": bson.M{"removedDate": removedDate, "featureState": model.FeatureStateRefused, "featureAuthorization": "", "updateDate": nowMillis}},
	)

	if err != nil || changed {
		return changed, err
	}

	return updateOne(ctx, collection, location,
		filter,
		bson.M{"$set": bson.M{"featureState": model.FeatureStateRefused, "featureAuthorization": "", "updateDate": nowMillis}},
	)
}

// RecommendationClearFeature records that a LOCAL account withdrew the consent its stamp gave this list (by
// turning off "discoverable" or going private), without removing itself: the row stays on the Qwerty profile
// under the usual rules, and is no longer federated.  It returns TRUE when a row changed.
func RecommendationClearFeature(ctx context.Context, collection data.Collection, ownerID primitive.ObjectID, actorID string, authorizationURL string, nowMillis int64) (bool, error) {
	return updateOne(ctx, collection, "queries.RecommendationClearFeature",
		bson.M{"userId": ownerID, "actorId": actorID, "featureAuthorization": authorizationURL, "deleteDate": 0},
		bson.M{"$set": bson.M{"featureState": model.FeatureStateRefused, "featureAuthorization": "", "updateDate": nowMillis}},
	)
}

// updateOne runs one conditional update and reports whether it changed a document
func updateOne(ctx context.Context, collection data.Collection, location string, filter bson.M, update bson.M) (bool, error) {

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	result, err := mongoCollection.UpdateOne(ctx, filter, update)

	if err != nil {
		return false, derp.Wrap(err, location, "Updating record")
	}

	return result.ModifiedCount == 1, nil
}

// withField returns a copy of a filter with one more field
func withField(filter bson.M, name string, value any) bson.M {

	result := make(bson.M, len(filter)+1)

	for key, existing := range filter {
		result[key] = existing
	}

	result[name] = value
	return result
}
