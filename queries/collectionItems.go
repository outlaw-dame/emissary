package queries

import (
	"context"
	"errors"
	"regexp"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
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

// newsFeedCollectionIndex is the partial index that holds exactly the NewsFeed rows a saved Collection brought
const newsFeedCollectionIndex = "idx_NewsFeed_Collection_CreateDate"

// newsFeedCollectionFilter matches the rows in newsFeedCollectionIndex.  Its keys are not in this filter, so
// MongoDB will not pick that index on its own, and with no match it would scan the whole collection.  Reads that
// only need to know whether any such row exists must pass the index as a hint (the index holds nothing else, so
// "nothing in it" is answered without looking at a single document).
var newsFeedCollectionFilter = bson.M{"deleteDate": 0, "origin.type": "COLLECTION"}

// NewsFeedHasCollectionItems returns TRUE when any User's feed holds a post a saved Collection brought.  It reads
// at most one row, through newsFeedCollectionIndex, so a server with none looks at no documents.
func NewsFeedHasCollectionItems(ctx context.Context, collection data.Collection) (bool, error) {

	const location = "queries.NewsFeedHasCollectionItems"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	found, err := hasDocument(ctx, m, newsFeedCollectionFilter, newsFeedCollectionIndex)

	if err != nil {
		return false, derp.Wrap(err, location, "Finding Collection items")
	}

	return found, nil
}

// NewsFeedNextCollectionCheck returns the address of the post a saved Collection brought that has gone longest
// without a check (one never checked comes first), skipping any checked at or after `cutoff` (Unix seconds) and
// any whose host is in `skipHosts` (host and port, as url.URL.Host gives them, compared without regard to case).
// It returns an empty string when nothing is left.  It reads the one row, in index order.
func NewsFeedNextCollectionCheck(ctx context.Context, collection data.Collection, cutoff int64, skipHosts []string) (string, error) {

	const location = "queries.NewsFeedNextCollectionCheck"

	m := mongoCollection(collection)

	if m == nil {
		return "", derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"deleteDate":          0,
		"origin.type":         "COLLECTION",
		"collectionCheckDate": bson.M{"$not": bson.M{"$gte": cutoff}},
	}

	if len(skipHosts) > 0 {

		hosts := make([]primitive.Regex, 0, len(skipHosts))

		for _, host := range skipHosts {
			// The address may carry credentials before the host, which still do not change where it goes
			hosts = append(hosts, primitive.Regex{Pattern: `^https?://([^/?#]*@)?` + regexp.QuoteMeta(host) + `([/?#]|$)`, Options: "i"})
		}

		filter["url"] = bson.M{"$nin": hosts}
	}

	opts := options.FindOne().SetSort(bson.D{{Key: "collectionCheckDate", Value: 1}}).SetProjection(bson.M{"url": 1})

	var row struct {
		URL string `bson:"url"`
	}

	err := m.FindOne(ctx, filter, opts).Decode(&row)

	if errors.Is(err, mongo.ErrNoDocuments) {
		return "", nil
	}

	if err != nil {
		return "", derp.Wrap(err, location, "Finding the next post to check")
	}

	return row.URL, nil
}

// NewsFeedMarkCollectionChecked records, on every copy of one post that a saved Collection brought, that it was
// checked at `now` (Unix seconds)
func NewsFeedMarkCollectionChecked(ctx context.Context, collection data.Collection, url string, now int64) error {

	const location = "queries.NewsFeedMarkCollectionChecked"

	m := mongoCollection(collection)

	if m == nil {
		return derp.Internal(location, "Invalid collection")
	}

	if url == "" {
		return nil
	}

	if _, err := m.UpdateMany(ctx, bson.M{"url": url, "deleteDate": 0, "origin.type": "COLLECTION"}, bson.M{"$set": bson.M{"collectionCheckDate": now}}); err != nil {
		return derp.Wrap(err, location, "Marking post checked", url)
	}

	return nil
}

// NewsFeedDeleteCollectionPost soft-deletes every copy of one post that a saved Collection brought, for a post
// its author deleted or made private since.  A copy a Following delivered is not touched: it has its own
// Delete to wait for.  `now` is Unix milliseconds, like every deleteDate.  It returns how many copies went.
func NewsFeedDeleteCollectionPost(ctx context.Context, collection data.Collection, url string, now int64) (int64, error) {

	const location = "queries.NewsFeedDeleteCollectionPost"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	if url == "" {
		return 0, nil
	}

	result, err := m.UpdateMany(ctx, bson.M{"url": url, "deleteDate": 0, "origin.type": "COLLECTION"}, bson.M{"$set": bson.M{"deleteDate": now, "updateDate": now}})

	if err != nil {
		return 0, derp.Wrap(err, location, "Deleting post", url)
	}

	return result.ModifiedCount, nil
}
