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

// UpsertFeatureAuthorization returns the live FeatureAuthorization a User granted to one collection at one
// requester's request, creating it when there is none, and reports whether this call inserted it.  It is one
// atomic upsert on (userId, collectionId, requesterActorId) among live rows, so a repeated FeatureRequest, or two
// arriving at two servers at once, leave one stamp and every caller receives the same one.  The unique index
// idx_FeatureAuthorization_User_Collection_Requester refuses a second insert when two upserts race past each
// other; the loser then reads the winner's row, and reports it as not inserted.
//
// The requester is part of the key because a collection is checked only to be on the requester's origin, not to
// be the requester's own: two actors on one server may each ask for the same collection, and each stamp is
// revoked to its own requester.
func UpsertFeatureAuthorization(ctx context.Context, collection data.Collection, userID primitive.ObjectID, collectionID string, requesterActorID string, requestID string, nowMillis int64) (model.FeatureAuthorization, bool, error) {

	const location = "queries.UpsertFeatureAuthorization"

	result := model.NewFeatureAuthorization()
	mintedID := result.FeatureAuthorizationID
	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return result, false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{
		"userId":           userID,
		"collectionId":     collectionID,
		"requesterActorId": requesterActorID,
		"deleteDate":       0,
	}

	update := bson.M{
		"$setOnInsert": bson.M{
			"_id":             mintedID,
			"requesterOrigin": uri.Host(requesterActorID),
			"requestId":       requestID,
			"createDate":      nowMillis,
			"updateDate":      nowMillis,
			"signature":       0,
		},
	}

	upsert := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	err := mongoCollection.FindOneAndUpdate(ctx, filter, update, upsert).Decode(&result)

	if err == nil {
		// The row carries the _id this call minted only when this call inserted it
		return result, result.FeatureAuthorizationID == mintedID, nil
	}

	// RULE: Two upserts that both missed the row both insert, and the unique index refuses the second.  The
	// row the winner inserted is the answer for both, and only the winner inserted it.
	if mongo.IsDuplicateKeyError(err) {
		if err := mongoCollection.FindOne(ctx, filter).Decode(&result); err != nil {
			return result, false, derp.Wrap(err, location, "Reading the FeatureAuthorization another writer inserted", userID)
		}
		return result, false, nil
	}

	return result, false, derp.Wrap(err, location, "Upserting FeatureAuthorization", userID)
}

// CountLiveFeatureAuthorizationsByOrigin counts the live stamps a User granted to requesters on one origin, as
// uri.Host writes it (UpsertFeatureAuthorization stores it with each stamp).  It reads the userId prefix of the
// unique index.
func CountLiveFeatureAuthorizationsByOrigin(ctx context.Context, collection data.Collection, userID primitive.ObjectID, origin string) (int64, error) {

	const location = "queries.CountLiveFeatureAuthorizationsByOrigin"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return 0, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	count, err := mongoCollection.CountDocuments(ctx, bson.M{
		"userId":          userID,
		"deleteDate":      0,
		"requesterOrigin": origin,
	})

	if err != nil {
		return 0, derp.Wrap(err, location, "Counting FeatureAuthorizations", userID)
	}

	return count, nil
}

// FeatureAuthorizationRevoke soft-deletes one live stamp of one User.  It returns TRUE only for the call that
// revoked it, so two servers revoking the same stamp at once send one Delete between them.
func FeatureAuthorizationRevoke(ctx context.Context, collection data.Collection, userID primitive.ObjectID, featureAuthorizationID primitive.ObjectID, nowMillis int64) (bool, error) {

	const location = "queries.FeatureAuthorizationRevoke"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	result, err := mongoCollection.UpdateOne(ctx,
		bson.M{"_id": featureAuthorizationID, "userId": userID, "deleteDate": 0},
		bson.M{"$set": bson.M{"deleteDate": nowMillis, "updateDate": nowMillis}},
	)

	if err != nil {
		return false, derp.Wrap(err, location, "Revoking FeatureAuthorization", featureAuthorizationID)
	}

	return result.ModifiedCount == 1, nil
}
