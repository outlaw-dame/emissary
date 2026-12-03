package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// RemoteProfile synchronizes the MongoDB indexes for the RemoteProfile collection
func RemoteProfile(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "RemoteProfile").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("RemoteProfile"), indexer.IndexSet{

		// idx_RemoteProfile_Recycle serves the nightly RecycleDomain purge (deleteDate > 0).
		"idx_RemoteProfile_Recycle": recycleIndex(),

		// One profile per actor: the upsert matches on it, and a lost race between two servers becomes a
		// duplicate-key error that the writer reads as "already saved".
		"idx_RemoteProfile_Actor": mongo.IndexModel{
			Keys:    bson.D{{Key: "actorId", Value: 1}},
			Options: options.Index().SetUnique(true).SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// Recommendable accounts by featured hashtag: the interest match
		"idx_RemoteProfile_FeaturedTags": mongo.IndexModel{
			Keys:    bson.D{{Key: "featuredTags", Value: 1}, {Key: "discoverable", Value: 1}, {Key: "indexable", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// FediDB's popular accounts by FediDB's rank: Suggestion's most_followed (RemoteProfile.QueryPopular).
		// Only rows FediDB listed as popular are indexed.  "fedidb" is model.RemoteProfileSourceKey of
		// model.DiscoverySourceFediDB, and "popular" is service.DiscoveryReasonPopular; change them together.
		"idx_RemoteProfile_FediDBPopular": mongo.IndexModel{
			Keys: bson.D{{Key: "sources.fedidb.reason", Value: 1}, {Key: "sources.fedidb.rank", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{
				"sources.fedidb.reason": "popular",
				"deleteDate":            0,
			}),
		},

		// Profiles by WebFinger handle: the members of a RemotePack, which a pack's page names by handle
		"idx_RemoteProfile_Handle": mongo.IndexModel{
			Keys:    bson.D{{Key: "handle", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// Profiles due for a refresh, oldest first
		"idx_RemoteProfile_Fetched": mongo.IndexModel{
			Keys:    bson.D{{Key: "fetchedDate", Value: 1}},
			Options: options.Index().SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
