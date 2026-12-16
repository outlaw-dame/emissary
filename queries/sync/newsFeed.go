package sync

import (
	"context"

	"github.com/EmissarySocial/emissary/tools/indexer"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// NewsFeed synchronizes the MongoDB indexes for the NewsFeed collection
func NewsFeed(ctx context.Context, database *mongo.Database) error {

	log.Trace().Str("database", database.Name()).Str("collection", "NewsFeed").Msg("COLLECTION:")

	return indexer.Sync(ctx, database.Collection("NewsFeed"), indexer.IndexSet{

		// idx_NewsFeed_Recycle serves the nightly RecycleDomain purge (deleteDate > 0).
		"idx_NewsFeed_Recycle": recycleIndex(),

		"idx_NewsFeed_User_Folder": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "folderId", Value: 1},
				{Key: "readDate", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		"idx_NewsFeed_User_CreateDate": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "folderId", Value: 1},
				{Key: "createDate", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		"idx_NewsFeed_URL": mongo.IndexModel{
			Keys: bson.D{
				{Key: "url", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		// The NewsItems that a followed hashtag brought, for cleanup when the User unfollows it
		"idx_NewsFeed_User_MatchedTags": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "matchedTags", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0, "matchedTags": bson.M{"$exists": true}}),
		},

		// The NewsItems that a saved Collection brought, for cleanup when the User unsaves it
		"idx_NewsFeed_User_CollectionIDs": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "collectionIds", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0, "collectionIds": bson.M{"$exists": true}}),
		},

		// NewsItems that rely on one FEP-044f stamp, so a Delete of the stamp marks them revoked without a scan:
		// one User's items when the Delete reaches their inbox, and every User's when a local author revokes
		// their own stamp.  Partial on the field existing, so the many items that quote nothing add nothing.
		"idx_NewsFeed_QuoteAuthorization": mongo.IndexModel{
			Keys: bson.D{
				{Key: "quoteAuthorization", Value: 1},
				{Key: "userId", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0, "quoteAuthorization": bson.M{"$exists": true}}),
		},

		// NewsItems that only a followed hashtag brought, oldest first, for the retention purge
		"idx_NewsFeed_Tag_CreateDate": mongo.IndexModel{
			Keys: bson.D{
				{Key: "createDate", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0, "origin.type": "TAG"}),
		},

		// NewsItems that only a saved Collection brought, oldest first, for the same retention purge
		"idx_NewsFeed_Collection_CreateDate": mongo.IndexModel{
			Keys: bson.D{
				{Key: "createDate", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0, "origin.type": "COLLECTION"}),
		},

		// The same NewsItems, least recently checked first (never checked sort first), for the reader's check that a
		// stored post still exists and is public
		"idx_NewsFeed_Collection_Checked": mongo.IndexModel{
			Keys: bson.D{
				{Key: "collectionCheckDate", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0, "origin.type": "COLLECTION"}),
		},

		// One User's feed, newest first.  The home timeline, For You and Subscriptions all read a page as "this
		// User's rows, rank below a cursor, highest rank first, one page".  With this index MongoDB walks the
		// User's rows in rank order and stops when the page is full, instead of examining every row the User
		// owns and sorting them in memory.  Partial on deleteDate: 0, which every NewsFeed query adds (notDeleted).
		//
		// On an existing deployment the index is built on the first start after this change.  Since MongoDB 4.2
		// an index build holds its exclusive lock only briefly at the start and the end, so reads and writes keep
		// running while it builds (the "background" option is ignored on 4.2 and later).
		"idx_NewsFeed_User_Rank": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "rank", Value: -1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},

		"idx_NewsFeed_User_Following": mongo.IndexModel{
			Keys: bson.D{
				{Key: "userId", Value: 1},
				{Key: "origin.followingId", Value: 1},
			},
			Options: options.Index().
				SetPartialFilterExpression(bson.M{"deleteDate": 0}),
		},
	})
}
