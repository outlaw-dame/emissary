package queries

import (
	"context"

	"github.com/benpate/data"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// UserSetProfileFingerprint writes a User's new profile fingerprint only while the stored one is still the one
// the caller read, so of two servers refreshing the same actor, one writes it (and federates the Update) and the
// other changes nothing.  It returns TRUE when it wrote.
func UserSetProfileFingerprint(ctx context.Context, collection data.Collection, userID primitive.ObjectID, oldFingerprint string, newFingerprint string) (bool, error) {
	return updateOne(ctx, collection, "queries.UserSetProfileFingerprint",
		bson.M{"_id": userID, "profileFingerprint": oldFingerprint, "deleteDate": 0},
		bson.M{"$set": bson.M{"profileFingerprint": newFingerprint}},
	)
}
