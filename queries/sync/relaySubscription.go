package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// RelaySubscription synchronizes the MongoDB indexes for the RelaySubscription collection
func RelaySubscription(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "RelaySubscription").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("RelaySubscription"), indexer.IndexSet{

		// One subscription per relay actor.  The sync task is signed per tag, but turbine checks a
		// signature before it writes the task, so two servers can still run the same sync at once;
		// this index refuses the second insert.  The collection is new, so nothing blocks the build.
		"idx_RelaySubscription_Relay_Kind_Value": mongo.IndexModel{
			Keys: bson.D{
				{Key: "relayHost", Value: 1},
				{Key: "kind", Value: 1},
				{Key: "value", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// The relay actor that signed an Announce or an Accept
		"idx_RelaySubscription_RelayActorID": mongo.IndexModel{
			Keys: bson.D{
				{Key: "relayActorId", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
