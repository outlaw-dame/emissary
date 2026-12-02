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

		// One live stamp per User per collection per requester.  A FeatureRequest is answered by an upsert on
		// these keys, and when two servers upsert at once, this index refuses the second insert, so a repeated
		// or concurrent request always yields the same stamp (and the same result URL).  The requester is a key
		// because two actors on one origin may ask for the same collection, and each stamp's revocation goes to
		// its own requester.  A revoked stamp is soft-deleted, which takes it out of the index, so a later
		// request mints a new one.  This replaced idx_FeatureAuthorization_User_Collection, which Sync drops;
		// the new keys are a superset of the old, so every existing row already satisfies it.
		"idx_FeatureAuthorization_User_Collection_Requester": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "collectionId", Value: 1},
				{Key: "requesterActorId", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
