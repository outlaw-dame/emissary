package queries

import (
	"context"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// UpsertBookmark saves a User's bookmark on a post in one atomic write, and reports whether it was
// new.  Saving a post twice, from two servers at once, leaves one bookmark: the upsert matches the
// live row, and idx_Bookmark_UserURL turns a lost race into a duplicate-key error, which means the
// other writer already saved it.
func UpsertBookmark(ctx context.Context, collection data.Collection, userID primitive.ObjectID, url string, kind string, nowMillis int64) (bool, error) {

	const location = "queries.UpsertBookmark"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return false, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{"userId": userID, "url": url, "deleteDate": 0}

	insert := bson.M{
		"_id":        primitive.NewObjectID(),
		"userId":     userID,
		"url":        url,
		"createDate": nowMillis,
		"updateDate": nowMillis,
		"deleteDate": 0,
	}

	// The kind known at save time (from the post in the User's feed), so the Saved list shows it even if
	// the snapshot never succeeds.  The snapshot confirms or corrects it.
	if kind != "" {
		insert["kind"] = kind
	}

	update := bson.M{"$setOnInsert": insert}

	result, err := mongoCollection.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if err != nil {
		if mongo.IsDuplicateKeyError(err) {
			return false, nil
		}
		return false, derp.Wrap(err, location, "Saving bookmark", userID, url)
	}

	return result.UpsertedCount > 0, nil
}

// SetBookmarkSnapshot records the copy of a saved post, its kind, and whether the original is still
// available.  It writes only these fields, so it never resurrects a bookmark the User removed meanwhile.
func SetBookmarkSnapshot(ctx context.Context, collection data.Collection, userID primitive.ObjectID, url string, kind string, snapshot model.BookmarkSnapshot, status string) error {

	return RawUpdate(ctx, collection,
		exp.Equal("userId", userID).AndEqual("url", url).AndEqual("deleteDate", 0),
		bson.M{"$set": bson.M{"kind": kind, "snapshot": snapshot, "status": status, "updateDate": time.Now().UnixMilli()}},
	)
}

// SetBookmarkStatus records that a saved post is unavailable, keeping its snapshot.  A kind, when known, fills
// one the bookmark does not have yet, so a post gone before its first snapshot still lists under its kind.
func SetBookmarkStatus(ctx context.Context, collection data.Collection, userID primitive.ObjectID, url string, status string, kind string, nowMillis int64) error {

	criteria := exp.Equal("userId", userID).AndEqual("url", url).AndEqual("deleteDate", 0)

	if err := RawUpdate(ctx, collection, criteria, bson.M{"$set": bson.M{"status": status, "updateDate": nowMillis}}); err != nil {
		return err
	}

	if kind == "" {
		return nil
	}

	return RawUpdate(ctx, collection, criteria.AndEqual("kind", nil), bson.M{"$set": bson.M{"kind": kind}})
}
