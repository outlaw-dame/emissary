package queries

import (
	"context"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/convert"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TagFollowDistinctValues returns every hashtag value that at least one live TagFollow names
func TagFollowDistinctValues(ctx context.Context, collection data.Collection) ([]string, error) {

	const location = "queries.TagFollowDistinctValues"

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Invalid collection")
	}

	values, err := m.Distinct(ctx, "value", bson.M{"deleteDate": 0})

	if err != nil {
		return nil, derp.Wrap(err, location, "Reading distinct values")
	}

	return convert.SliceOfString(values), nil
}

// noResponse matches a NewsItem the User has not liked, disliked, or boosted.  The map is omitted
// when empty, so both shapes count.
func noResponse() bson.M {
	return bson.M{"$or": bson.A{
		bson.M{"response": bson.M{"$exists": false}},
		bson.M{"response": bson.M{}},
	}}
}

// noCollections matches a NewsItem that no saved Collection brought.  The list is omitted when empty, and a
// $pull can leave an empty one behind, so both shapes count.
func noCollections() bson.M {
	return bson.M{"$or": bson.A{
		bson.M{"collectionIds": bson.M{"$exists": false}},
		bson.M{"collectionIds": bson.M{"$size": 0}},
	}}
}

// NewsFeedRemoveMatchedTag takes one followed hashtag off a User's NewsItems.  Items that only this
// tag brought (origin TAG or COLLECTION, no other matched tag, no saved Collection, no response from the
// User) are soft-deleted; every
// other item just loses the tag.  It returns how many items were deleted.  Two plain update
// statements, so it costs the same for ten items or ten thousand, and each is atomic per document.
func NewsFeedRemoveMatchedTag(ctx context.Context, collection data.Collection, userID primitive.ObjectID, value string, now int64) (int64, error) {

	const location = "queries.NewsFeedRemoveMatchedTag"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	// Delete the items whose only reason was this tag
	onlyThisTag := bson.M{
		"userId":      userID,
		"deleteDate":  0,
		"origin.type": bson.M{"$in": bson.A{"TAG", "COLLECTION"}}, // a Collection's item that lost its Collection is only this tag's now
		"matchedTags": bson.A{value},
		"$and":        bson.A{noResponse(), noCollections()},
	}

	deleted, err := m.UpdateMany(ctx, onlyThisTag, bson.M{"$set": bson.M{"deleteDate": now, "updateDate": now}})

	if err != nil {
		return 0, derp.Wrap(err, location, "Deleting items that only this tag brought", userID, value)
	}

	// Every other item keeps its place, without the tag
	withThisTag := bson.M{
		"userId":      userID,
		"deleteDate":  0,
		"matchedTags": value,
	}

	if _, err := m.UpdateMany(ctx, withThisTag, bson.M{"$pull": bson.M{"matchedTags": value}}); err != nil {
		return 0, derp.Wrap(err, location, "Removing tag from items", userID, value)
	}

	return deleted.ModifiedCount, nil
}

// indirectOrigins are the origin types of a NewsItem that no Following delivered: a followed hashtag or a saved
// Collection brought it.  Nothing else ages these out, because they belong to no Following and so no PurgeDuration applies.
var indirectOrigins = []string{"TAG", "COLLECTION"}

// NewsFeedPurgeIndirectItems soft-deletes the NewsItems that only a followed hashtag or a saved Collection
// brought, created before the cutoff (Unix milliseconds), that the User never responded to.  A busy tag can bring
// thousands of posts a day and a saved Collection brings its members' posts to every User who saved it, so these
// are the rows that grow without anyone asking.  It returns how many items were deleted.
//
// It is one statement for both origins, written as a rooted $or with one branch per origin type so each branch
// is served by its own partial index (idx_NewsFeed_Tag_CreateDate, idx_NewsFeed_Collection_CreateDate).
func NewsFeedPurgeIndirectItems(ctx context.Context, collection data.Collection, cutoff int64, now int64) (int64, error) {

	const location = "queries.NewsFeedPurgeIndirectItems"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	branches := make(bson.A, 0, len(indirectOrigins))

	for _, origin := range indirectOrigins {
		branches = append(branches, bson.M{
			"deleteDate":  0,
			"origin.type": origin,
			"createDate":  bson.M{"$lt": cutoff},
			"$and":        bson.A{noResponse()},
		})
	}

	result, err := m.UpdateMany(ctx, bson.M{"$or": branches}, bson.M{"$set": bson.M{"deleteDate": now, "updateDate": now}})

	if err != nil {
		return 0, derp.Wrap(err, location, "Purging indirect items")
	}

	return result.ModifiedCount, nil
}
