package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// SuggestionDismissal synchronizes the MongoDB indexes for the SuggestionDismissal collection
func SuggestionDismissal(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "SuggestionDismissal").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("SuggestionDismissal"), indexer.IndexSet{

		// One row per User per dismissed account.  Two servers dismissing the same account at once both
		// upsert, and this index refuses the second insert.  It also serves the "which of these accounts
		// did the User dismiss" lookup.  Rows are never soft-deleted, so the index is not partial, and the
		// collection is new, so no legacy duplicates can block the build.
		"idx_SuggestionDismissal_User_Actor": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "actorId", Value: 1},
			},
			Options: options.Index().SetUnique(true),
		},
	})
}
