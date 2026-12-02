package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// UpsertFeatureAuthorization returns the live FeatureAuthorization a User granted to one collection, creating it
// when there is none.  It is one atomic upsert on (userId, collectionId) among live rows, so a repeated
// FeatureRequest, or two arriving at two servers at once, leave one stamp and every caller receives the same
// one.  The unique index idx_FeatureAuthorization_User_Collection refuses a second insert when two upserts race
// past each other; the loser then reads the winner's row.  A stamp that already exists keeps its requester and
// request: only the first request's values are stored.
func UpsertFeatureAuthorization(ctx context.Context, collection data.Collection, userID primitive.ObjectID, collectionID string, requesterActorID string, requestID string, nowMillis int64) (model.FeatureAuthorization, error) {

	const location = "queries.UpsertFeatureAuthorization"

	result := model.NewFeatureAuthorization()
	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return result, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{
		"userId":       userID,
		"collectionId": collectionID,
		"deleteDate":   0,
	}

	update := bson.M{
		"$setOnInsert": bson.M{
			"_id":              result.FeatureAuthorizationID,
			"requesterActorId": requesterActorID,
			"requestId":        requestID,
			"createDate":       nowMillis,
			"updateDate":       nowMillis,
			"signature":        0,
		},
	}

	upsert := options.FindOneAndUpdate().SetUpsert(true).SetReturnDocument(options.After)

	err := mongoCollection.FindOneAndUpdate(ctx, filter, update, upsert).Decode(&result)

	if err == nil {
		return result, nil
	}

	// RULE: Two upserts that both missed the row both insert, and the unique index refuses the second.  The
	// row the winner inserted is the answer for both.
	if mongo.IsDuplicateKeyError(err) {
		if err := mongoCollection.FindOne(ctx, filter).Decode(&result); err != nil {
			return result, derp.Wrap(err, location, "Reading the FeatureAuthorization another writer inserted", userID)
		}
		return result, nil
	}

	return result, derp.Wrap(err, location, "Upserting FeatureAuthorization", userID)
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
