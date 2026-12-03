package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// RemotePack synchronizes the MongoDB indexes for the RemotePack collection, which holds the starter packs
// that discovery reads from other websites (fedidevs.com)
func RemotePack(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "RemotePack").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("RemotePack"), indexer.IndexSet{

		// One pack per page.  queries.UpsertRemotePack matches on it, and a lost race between two servers
		// becomes a duplicate-key error that the writer retries as an update.  The collection is new, so no
		// legacy duplicates can block the build.
		"idx_RemotePack_Source": mongo.IndexModel{
			Keys:    bson.D{{Key: "sourceUrl", Value: 1}},
			Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// A source's packs listed lately, in the source's order: starter packs, and the purge of old packs
		"idx_RemotePack_Fetched": mongo.IndexModel{
			Keys: bson.D{{Key: "source", Value: 1}, {Key: "fetchedDate", Value: 1}},
		},
	})
}
