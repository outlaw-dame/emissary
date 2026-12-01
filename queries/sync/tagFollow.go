package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// TagFollow synchronizes the MongoDB indexes for the TagFollow collection
func TagFollow(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "TagFollow").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("TagFollow"), indexer.IndexSet{

		// One live follow per User per tag.  Two servers following the same tag for the same User
		// at once both try to insert, and this index refuses the second (TagFollow.Follow reloads
		// the winner).  The collection is new, so no legacy duplicates can block the build.
		"idx_TagFollow_User_Value": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "value", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// The User's followed tags, newest first (the Mastodon API's followed_tags)
		"idx_TagFollow_User_CreateDate": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "createDate", Value: -1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// "Who follows any of these tags" (fan-out) and "does anyone still follow this tag"
		// (relay demand)
		"idx_TagFollow_Value": mongo.IndexModel{
			Keys: bson.D{
				{Key: "value", Value: 1},
				{Key: "userId", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
