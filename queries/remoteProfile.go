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

// UpsertRemoteProfile writes what an actor says about itself onto its RemoteProfile in one atomic write,
// creating it if needed, and adds the source that listed it.  Each source writes only its own
// `sources.{name}` key, so two servers refreshing the same actor for different sources never lose either.
// A duplicate-key error means another server created it at the same moment; the write is retried once as
// an update, which then matches.
func UpsertRemoteProfile(ctx context.Context, collection data.Collection, profile *model.RemoteProfile, source *model.RemoteProfileSource, nowMillis int64) error {

	const location = "queries.UpsertRemoteProfile"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	set := bson.M{
		"handle":        profile.Handle,
		"name":          profile.Name,
		"iconUrl":       profile.IconURL,
		"actorType":     profile.ActorType,
		"accountType":   profile.AccountType,
		"discoverable":  profile.Discoverable,
		"indexable":     profile.Indexable,
		"isBot":         profile.IsBot,
		"isLocked":      profile.IsLocked,
		"isSuspended":   profile.IsSuspended,
		"isMemorial":    profile.IsMemorial,
		"movedTo":       profile.MovedTo,
		"optOutMarkers": profile.OptOutMarkers,
		"isOptedOut":    profile.IsOptedOut,
		"featuredTags":  profile.FeaturedTags,
		"pinnedIds":     profile.PinnedIDs,
		"fetchedDate":   profile.FetchedDate,
		"updateDate":    nowMillis,
	}

	if source != nil {
		set["sources."+source.Name] = source
	}

	update := bson.M{
		"$set": set,
		"$setOnInsert": bson.M{
			"_id":        primitive.NewObjectID(),
			"actorId":    profile.ActorID,
			"createDate": nowMillis,
			"deleteDate": 0,
		},
	}

	filter := bson.M{"actorId": profile.ActorID, "deleteDate": 0}

	_, err := mongoCollection.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if mongo.IsDuplicateKeyError(err) {
		_, err = mongoCollection.UpdateOne(ctx, filter, update)
	}

	if err != nil {
		return derp.Wrap(err, location, "Saving RemoteProfile", profile.ActorID)
	}

	return nil
}
