package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// GuestCodeUse synchronizes the MongoDB indexes for the GuestCodeUse collection
func GuestCodeUse(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "GuestCodeUse").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("GuestCodeUse"), indexer.IndexSet{

		// Rows delete themselves once the code they record could no longer be used.  The unique key
		// is the row's _id, which MongoDB always indexes.
		"idx_GuestCodeUse_Expire": mongo.IndexModel{
			Keys:    bson.D{{Key: "expireAt", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(0),
		},
	})
}
