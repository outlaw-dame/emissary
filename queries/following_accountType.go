package queries

import (
	"context"

	"github.com/benpate/data"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SetFollowingAccountType records what a followed actor declares about itself.  It writes only
// these two fields, so a poll that refreshes them cannot overwrite a change a request made to the
// same record in the meantime.
func SetFollowingAccountType(ctx context.Context, collection data.Collection, followingID primitive.ObjectID, accountType string, isBot bool) error {

	return RawUpdate(ctx, collection,
		exp.Equal("_id", followingID),
		bson.M{"$set": bson.M{"accountType": accountType, "isBot": isBot}},
	)
}

// SetFollowingHasArticles marks a Following as one that publishes long-form Articles.  The flag
// only ever turns on, and the filter skips a record already marked, so concurrent deliveries on
// several servers write it once and never race a reset.
func SetFollowingHasArticles(ctx context.Context, collection data.Collection, followingID primitive.ObjectID) error {

	return RawUpdate(ctx, collection,
		exp.Equal("_id", followingID).AndNotEqual("hasArticles", true),
		bson.M{"$set": bson.M{"hasArticles": true}},
	)
}
