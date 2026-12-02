package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// PollVote synchronizes the MongoDB indexes for the PollVote collection
func PollVote(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "PollVote").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("PollVote"), indexer.IndexSet{

		// One ballot per voter per poll.  This index is what makes voting safe across servers: a
		// second ballot from the same voter is refused by the database, never by a read first.
		// It also serves the tally, which matches on pollId.  The collection is new, so no legacy
		// duplicates can block the build.
		"idx_PollVote_Poll_Voter": mongo.IndexModel{
			Keys: bson.D{
				{Key: "pollId", Value: 1},
				{Key: "voterUrl", Value: 1},
			},
			Options: options.Index().SetUnique(true),
		},

		// A local User's own votes, for `voted` and `own_votes` across a timeline
		"idx_PollVote_User_Poll": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "pollId", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"userId": bson.M{"$exists": true}}),
		},
	})
}
