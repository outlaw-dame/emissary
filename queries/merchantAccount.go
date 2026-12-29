package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// MerchantAccountInsertOnce writes the MerchantAccount only if its User has no live account of the
// same type and mode yet, and reports whether it did. A second call for the same User, from this
// server or another, writes nothing and returns FALSE, so the caller loads the existing row.
//
// idx_MerchantAccount_StripeConnect_Unique backs this up: a racing writer that slips past the
// match gets a duplicate-key error, which also means the other writer won. Inside a transaction
// the server aborts on that error, and the driver runs the whole transaction again, so the retry
// finds the winner and never reaches this write.
func MerchantAccountInsertOnce(ctx context.Context, collection data.Collection, merchantAccount *model.MerchantAccount) (bool, error) {

	const location = "queries.MerchantAccountInsertOnce"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{
		"userId":     merchantAccount.UserID,
		"type":       merchantAccount.Type,
		"liveMode":   merchantAccount.LiveMode,
		"deleteDate": 0,
	}

	result, err := mongoCollection.UpdateOne(ctx, filter, bson.M{"$setOnInsert": merchantAccount}, options.Update().SetUpsert(true))

	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return false, derp.Wrap(err, location, "Creating MerchantAccount", merchantAccount.UserID, merchantAccount.Type)
	}

	return result.UpsertedCount > 0, nil
}
