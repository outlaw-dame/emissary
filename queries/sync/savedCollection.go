package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// SavedCollection synchronizes the MongoDB indexes for the SavedCollection collection
func SavedCollection(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "SavedCollection").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("SavedCollection"), indexer.IndexSet{

		// One row per User per Collection.  Two servers saving the same Collection at once both upsert, and
		// this index refuses the second insert.  It also serves the "did this User save it" lookup and the
		// unsave.  Rows are never soft-deleted, so the index is not partial, and the collection is new, so
		// no legacy duplicates can block the build.
		"idx_SavedCollection_User_Collection": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "collectionId", Value: 1},
			},
			Options: options.Index().SetUnique(true),
		},

		// Pages a User's saved Collections, newest first.  _id leads with the creation time, so sorting
		// on it needs no separate date index, and it doubles as the paging cursor.
		"idx_SavedCollection_User_Created": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "_id", Value: -1},
			},
		},

		// Counts how many Users saved a Collection, and finds every save of one when its owner is deleted
		"idx_SavedCollection_Collection": mongo.IndexModel{
			Keys: bson.D{
				{Key: "collectionId", Value: 1},
			},
		},
	})
}
