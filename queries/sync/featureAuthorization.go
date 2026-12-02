package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// FeatureAuthorization synchronizes the MongoDB indexes for the FeatureAuthorization collection
func FeatureAuthorization(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "FeatureAuthorization").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("FeatureAuthorization"), indexer.IndexSet{

		// One live stamp per User per collection.  A FeatureRequest is answered by an upsert on these keys,
		// and when two servers upsert at once, this index refuses the second insert, so a repeated or
		// concurrent request always yields the same stamp (and the same result URL).  A revoked stamp is
		// soft-deleted, which takes it out of the index, so a later request mints a new one.  The collection
		// is new, so no legacy duplicates can block the build.
		"idx_FeatureAuthorization_User_Collection": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "collectionId", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
