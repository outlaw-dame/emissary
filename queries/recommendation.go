package queries

import (
	"context"

	"github.com/benpate/data"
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
