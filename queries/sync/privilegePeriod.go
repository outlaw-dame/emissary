package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// PrivilegePeriod synchronizes the MongoDB indexes for the PrivilegePeriod collection.
// It has no recycle index: periods are never recycled (see queries/privilegePeriod.go).
func PrivilegePeriod(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "PrivilegePeriod").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("PrivilegePeriod"), indexer.IndexSet{

		// idx_PrivilegePeriod_Open allows one open period per Privilege, so two servers
		// opening the same period at once cannot both insert one
		"idx_PrivilegePeriod_Open": mongo.IndexModel{
			Keys: bson.D{
				{Key: "privilegeId", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"endDate": int64(0)}),
		},

		// idx_PrivilegePeriod_Privilege finds every period of one Privilege
		"idx_PrivilegePeriod_Privilege": mongo.IndexModel{
			Keys: bson.D{
				{Key: "privilegeId", Value: 1},
				{Key: "endDate", Value: 1},
			},
		},

		// idx_PrivilegePeriod_Identity serves the "yours to keep" lookup by Identity
		"idx_PrivilegePeriod_Identity": mongo.IndexModel{
			Keys: bson.D{
				{Key: "identityId", Value: 1},
				{Key: "endDate", Value: 1},
			},
		},

		// idx_PrivilegePeriod_Identifier serves the same lookup by email, webfinger, or actor
		"idx_PrivilegePeriod_Identifier": mongo.IndexModel{
			Keys: bson.D{
				{Key: "identifierType", Value: 1},
				{Key: "identifierValue", Value: 1},
				{Key: "endDate", Value: 1},
			},
		},
	})
}
