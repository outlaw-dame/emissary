package queries

import (
	"context"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// noMatchedTags matches a NewsItem that no followed hashtag brought.  The list is omitted when empty, and a
// $pull can leave an empty one behind, so both shapes count.
func noMatchedTags() bson.M {
	return bson.M{"$or": bson.A{
		bson.M{"matchedTags": bson.M{"$exists": false}},
		bson.M{"matchedTags": bson.M{"$size": 0}},
	}}
}

// NewsFeedRemoveCollection takes one saved Collection off the NewsItems of the named Users.  It is the one
// removal behind unsaving a Collection, an account leaving a Collection, and a Collection's owner going away.
//
// An item that only this Collection brought (origin COLLECTION, this id its only one, no followed hashtag, and
// no response from the User) is soft-deleted.  Every other item that names the Collection keeps its place and
// just loses the id.  `keepAuthors` lists the accounts whose posts the Collection still carries: items by
// anyone else are the ones removed, so a caller that only lost one member passes everyone else.  Nil removes the
// Collection from every item.
//
// Every statement names the Users in its criteria, so it can never read or change anyone else's feed, and the
// call refuses to run without any.  Callers keep `userIDs` short (a few hundred): the filter is one $in.  It
// returns how many items were deleted.  It is idempotent: a second call matches nothing.
func NewsFeedRemoveCollection(ctx context.Context, collection data.Collection, userIDs []primitive.ObjectID, collectionID string, keepAuthors []string, now int64) (int64, error) {

	const location = "queries.NewsFeedRemoveCollection"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	// RULE: never run without a User: a missing scope must not widen into everyone's feeds
	if len(userIDs) == 0 || collectionID == "" {
		return 0, nil
	}

	// Items by an account the Collection still features are not this call's business
	removable := func(criteria bson.M) bson.M {

		if len(keepAuthors) > 0 {
			criteria["origin.url"] = bson.M{"$nin": keepAuthors}
		}

		return criteria
	}

	// Delete the items whose only reason was this Collection
	onlyThisCollection := removable(bson.M{
		"userId":        bson.M{"$in": userIDs},
		"deleteDate":    0,
		"origin.type":   "COLLECTION",
		"collectionIds": bson.A{collectionID},
		"$and":          bson.A{noResponse(), noMatchedTags()},
	})

	deleted, err := m.UpdateMany(ctx, onlyThisCollection, bson.M{"$set": bson.M{"deleteDate": now, "updateDate": now}})

	if err != nil {
		return 0, derp.Wrap(err, location, "Deleting items that only this Collection brought", collectionID)
	}

	// Every other item keeps its place, without the id
	withThisCollection := removable(bson.M{
		"userId":        bson.M{"$in": userIDs},
		"deleteDate":    0,
		"collectionIds": collectionID,
	})

	if _, err := m.UpdateMany(ctx, withThisCollection, bson.M{"$pull": bson.M{"collectionIds": collectionID}}); err != nil {
		return 0, derp.Wrap(err, location, "Removing Collection from items", collectionID)
	}

	return deleted.ModifiedCount, nil
}
