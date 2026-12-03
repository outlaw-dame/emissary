package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// UpsertRemotePack writes what a pack's page says onto its RemotePack in one atomic write, creating it if
// needed.  It follows UpsertRemoteProfile's rules: the unique sourceUrl index arbitrates creation, and a read
// never overwrites a newer one (the write matches only a record whose fetchedDate is not later than this
// one's).  A duplicate-key error means the record exists but did not match, so the write is retried once as
// an update, which applies when another server created it at the same moment and matches nothing when the
// stored copy is newer.  It runs outside a transaction, so a duplicate-key error aborts nothing.
func UpsertRemotePack(ctx context.Context, collection data.Collection, pack *model.RemotePack, nowMillis int64) error {

	const location = "queries.UpsertRemotePack"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	update := bson.M{
		"$set": bson.M{
			"source":        pack.Source,
			"name":          pack.Name,
			"description":   pack.Description,
			"languages":     nonNil(pack.Languages),
			"members":       nonNil(pack.Members),
			"topics":        nonNil(pack.Topics),
			"topicsDerived": pack.TopicsDerived,
			"rank":          pack.Rank,
			"fetchedDate":   pack.FetchedDate,
			"updateDate":    nowMillis,
		},
		"$setOnInsert": bson.M{
			"_id":        primitive.NewObjectID(),
			"createDate": nowMillis,
		},
	}

	// RULE: never overwrite a newer read.  sourceUrl and deleteDate reach an inserted row from this filter.
	filter := bson.M{
		"sourceUrl":   pack.SourceURL,
		"deleteDate":  0,
		"fetchedDate": bson.M{"$lte": pack.FetchedDate},
	}

	_, err := mongoCollection.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if mongo.IsDuplicateKeyError(err) {
		_, err = mongoCollection.UpdateOne(ctx, filter, update)
	}

	if err != nil {
		return derp.Wrap(err, location, "Saving RemotePack", pack.SourceURL)
	}

	return nil
}

// PurgeRemotePacks hard-deletes a source's packs that it has not listed since `before` (Unix epoch SECONDS),
// so packs a source dropped do not accumulate
func PurgeRemotePacks(ctx context.Context, collection data.Collection, source string, before int64) error {

	const location = "queries.PurgeRemotePacks"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	if _, err := mongoCollection.DeleteMany(ctx, bson.M{"source": source, "fetchedDate": bson.M{"$lt": before}}); err != nil {
		return derp.Wrap(err, location, "Purging RemotePacks", source)
	}

	return nil
}
