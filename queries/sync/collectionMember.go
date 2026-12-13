package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// CollectionMember synchronizes the MongoDB indexes for the CollectionMember collection
func CollectionMember(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "CollectionMember").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("CollectionMember"), indexer.IndexSet{

		// One row per account.  Two servers creating the same row at once both upsert, and this index refuses
		// the second insert.  Rows are hard-deleted and never carry a deleteDate, so the index is not partial,
		// and the collection is new, so no legacy duplicates can block the build.
		"idx_CollectionMember_Actor": mongo.IndexModel{
			Keys: bson.D{
				{Key: "actorId", Value: 1},
			},
			Options: options.Index().SetUnique(true),
		},

		// Picks the accounts that have waited longest for a read
		"idx_CollectionMember_NextFetch": mongo.IndexModel{
			Keys: bson.D{
				{Key: "nextFetch", Value: 1},
			},
		},
	})
}
