package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// RemoteProfileQueued synchronizes the MongoDB indexes for the RemoteProfileQueued collection, which records
// when each remote actor was last queued for a read on behalf of follow suggestions
func RemoteProfileQueued(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "RemoteProfileQueued").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("RemoteProfileQueued"), indexer.IndexSet{

		// One row per actor.  queries.ClaimRemoteProfileQueue upserts on it, and this index turns a lost race
		// between two servers into a duplicate-key error, so only one of them queues the read.  It also serves
		// the "which of these actors were queued lately" lookup.  Rows are never soft-deleted, so the index is
		// not partial, and the collection is new, so no legacy duplicates can block the build.
		"idx_RemoteProfileQueued_Actor": mongo.IndexModel{
			Keys:    bson.D{{Key: "actorId", Value: 1}},
			Options: options.Index().SetUnique(true),
		},
	})
}
