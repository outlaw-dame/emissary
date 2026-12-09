package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// QuoteAuthorization synchronizes the MongoDB indexes for the QuoteAuthorization collection
func QuoteAuthorization(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "QuoteAuthorization").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("QuoteAuthorization"), indexer.IndexSet{

		// One live stamp per quote of a Stream.  A QuoteRequest is answered by an upsert on these keys, and
		// when two servers upsert at once, this index refuses the second insert, so a repeated or concurrent
		// request always yields the same stamp (and the same result URL).  A revoked stamp is soft-deleted,
		// which takes it out of the index, so a later request mints a new one.  This is a new collection, so
		// the index needs no reconcile.
		"idx_QuoteAuthorization_Stream_Quote": mongo.IndexModel{
			Keys: bson.D{
				{Key: "streamId", Value: 1},
				{Key: "quoteUri", Value: 1},
			},
			Options: options.Index().
				SetUnique(true).
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// Revoked stamps whose revocation is not finished yet, which are picked up and finished again.  Nearly
		// always empty, so a scan for them is a few index entries.  The keys lead with "finished" because
		// MongoDB refuses a partial filter on an index that is only on _id.  The scan asks for finished ==
		// false, newest _id first, which this index serves.
		"idx_QuoteAuthorization_Unfinished": mongo.IndexModel{
			Keys: bson.D{
				{Key: "finished", Value: 1},
				{Key: "_id", Value: -1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"finished": false}),
		},

		// An author's live stamps, newest first: revoking everything a blocked actor or domain holds, and
		// deleting a User
		"idx_QuoteAuthorization_User": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "_id", Value: -1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
