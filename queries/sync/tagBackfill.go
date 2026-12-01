package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// TagBackfill synchronizes the MongoDB indexes for the TagBackfill ledger (see queries.TagBackfillClaim)
func TagBackfill(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "TagBackfill").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("TagBackfill"), indexer.IndexSet{

		// One row per User per tag, so two servers starting the same backfill claim it once.  The
		// rows are hard-deleted and the collection is new, so no duplicate can block the build.
		"idx_TagBackfill_User_Value": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "value", Value: 1},
			},
			Options: options.Index().SetUnique(true),
		},

		// The User's backfills in the last day
		"idx_TagBackfill_User_CreateDate": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "createDate", Value: -1},
			},
		},

		// The domain's backfills in the current window, and the sweep's purge
		"idx_TagBackfill_CreateDate": mongo.IndexModel{
			Keys: bson.D{
				{Key: "createDate", Value: -1},
			},
		},
	})
}
