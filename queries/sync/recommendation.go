package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// Recommendation synchronizes the MongoDB indexes for the Recommendation collection
func Recommendation(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "Recommendation").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("Recommendation"), indexer.IndexSet{

		// One live row per publication per recommended account.  Two servers adding the same account to
		// the same list at once both try to insert, and this index refuses the second.  A row the
		// recommended account removed itself from is still live (removedDate is set, deleteDate is not), so
		// it refuses a second row too.  The collection is new, so no legacy duplicates can block the build.
		"idx_Recommendation_User_Actor": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "actorId", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// "Which lists include this account" (QueryRecommendingMe), and the removed-row lookup that
		// refuses re-adding an account that removed itself
		"idx_Recommendation_Actor_User": mongo.IndexModel{
			Keys: bson.D{
				{Key: "actorId", Value: 1},
				{Key: "userId", Value: 1},
			},
		},

		// An inbound Accept or Reject names the FeatureRequest it answers (FEP-7aa9).  Only rows that sent
		// one are indexed.
		"idx_Recommendation_FeatureRequest": mongo.IndexModel{
			Keys: bson.D{
				{Key: "featureRequestId", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"featureRequestId": bson.M{"$gt": ""}}),
		},

		// An inbound Delete names the FeatureAuthorization it revokes.  Only rows that hold one are indexed.
		"idx_Recommendation_FeatureAuthorization": mongo.IndexModel{
			Keys: bson.D{
				{Key: "featureAuthorization", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"featureAuthorization": bson.M{"$gt": ""}}),
		},
	})
}
