package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// FollowDelivery synchronizes the MongoDB indexes for the FollowDelivery collection
func FollowDelivery(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "FollowDelivery").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("FollowDelivery"), indexer.IndexSet{

		// Records expire on their own, a month after the last write
		"idx_FollowDelivery_Expire": mongo.IndexModel{
			Keys:    bson.D{{Key: "expireAt", Value: 1}},
			Options: options.Index().SetExpireAfterSeconds(0),
		},
	})
}
