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

// NewsFeedPurgeTagItems soft-deletes the NewsItems that only a followed hashtag brought, created
// before the cutoff (Unix milliseconds), that the User never responded to.  A busy tag can bring
// thousands of posts a day, and nothing else ages a tag's items out: they belong to no Following,
// so no PurgeDuration applies.  It returns how many items were deleted.
func NewsFeedPurgeTagItems(ctx context.Context, collection data.Collection, cutoff int64, now int64) (int64, error) {

	const location = "queries.NewsFeedPurgeTagItems"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	criteria := bson.M{
		"deleteDate":  0,
		"origin.type": "TAG",
		"createDate":  bson.M{"$lt": cutoff},
		"$and":        bson.A{noResponse()},
	}

	result, err := m.UpdateMany(ctx, criteria, bson.M{"$set": bson.M{"deleteDate": now, "updateDate": now}})

	if err != nil {
		return 0, derp.Wrap(err, location, "Purging tag items")
	}

	return result.ModifiedCount, nil
}
