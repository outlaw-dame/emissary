package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// User synchronizes the MongoDB indexes for the User collection
func User(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "User").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("User"), indexer.IndexSet{

		// idx_User_Recycle serves the nightly RecycleDomain purge (deleteDate > 0).
		"idx_User_Recycle": recycleIndex(),

		"idx_User_Username": mongo.IndexModel{
			Keys: bson.D{
				{Key: "username", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{
					"deleteDate": 0,
				}),
		},

		"idx_User_Email": mongo.IndexModel{
			Keys: bson.D{
				{Key: "emailAddress", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{
					"deleteDate": 0,
				}),
		},

		"idx_User_Profile": mongo.IndexModel{
			Keys: bson.D{
				{Key: "profileUrl", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{
					"deleteDate": 0,
				}),
		},

		// idx_User_Hashtags serves follow suggestions by interest (Suggestion.addInterests), which match a
		// User's profile hashtags without regard to case.  A query with a collation can use only an index
		// with the same collation, so this one matches option.CaseSensitive(false).
		"idx_User_Hashtags": mongo.IndexModel{
			Keys: bson.D{
				{Key: "hashtags", Value: 1},
			},
			Options: options.Index().
				SetCollation(&options.Collation{Locale: "en", Strength: 2}).
				SetPartialFilterExpression(bson.M{
					"deleteDate": 0,
				}),
		},

		// idx_User_Primary allows one live primary user per domain, whichever server writes it
		"idx_User_Primary": mongo.IndexModel{
			Keys: bson.D{
				{Key: "isPrimary", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{
					"isPrimary":  true,
					"deleteDate": 0,
				}),
		},
	})
}
