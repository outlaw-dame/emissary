package queries

import (
	"context"
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/vocab"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
	"go.mongodb.org/mongo-driver/mongo/options"
)

// UpsertRemoteProfile writes what an actor says about itself onto its RemoteProfile in one atomic write,
// creating it if needed, and adds the source that listed it.
//
// Three rules make it safe with several servers writing at once:
//
//   - Each source writes only its own `sources.{key}` entry, so two servers refreshing the same actor for
//     different sources never lose either.  The key is model.RemoteProfileSourceKey, because a source name
//     can hold a "." or a "$", which MongoDB would read as a path or an operator.
//   - A fetch never overwrites a newer one: the write matches only a record whose fetchedDate is not later
//     than this fetch's.
//   - The unique actorId index arbitrates creation.  A duplicate-key error means the record exists but did
//     not match: either another server created it at the same moment, or it holds a newer fetch.  The write
//     is retried once as an update, which applies in the first case and matches nothing in the second; a
//     stale fetch then records only its source.
//
// It runs outside a transaction, so a duplicate-key error aborts nothing.
func UpsertRemoteProfile(ctx context.Context, collection data.Collection, profile *model.RemoteProfile, source *model.RemoteProfileSource, nowMillis int64) error {

	const location = "queries.UpsertRemoteProfile"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	set, unset := remoteProfileFields(profile, nowMillis)

	if source != nil {
		set[sourcePath(source)] = source
	}

	update := bson.M{
		"$set":   set,
		"$unset": unset,
		"$setOnInsert": bson.M{
			"_id":        primitive.NewObjectID(),
			"actorId":    profile.ActorID,
			"createDate": nowMillis,
			"deleteDate": 0,
		},
	}

	// RULE: never overwrite a newer fetch
	filter := bson.M{
		"actorId":     profile.ActorID,
		"deleteDate":  0,
		"fetchedDate": bson.M{"$lte": profile.FetchedDate},
	}

	_, err := mongoCollection.UpdateOne(ctx, filter, update, options.Update().SetUpsert(true))

	if mongo.IsDuplicateKeyError(err) {

		var result *mongo.UpdateResult
		result, err = mongoCollection.UpdateOne(ctx, filter, update)

		// A newer fetch is stored.  Keep it, and record only that this source listed the account.
		if (err == nil) && (result.MatchedCount == 0) && (source != nil) {
			_, err = mongoCollection.UpdateOne(ctx,
				bson.M{"actorId": profile.ActorID, "deleteDate": 0},
				bson.M{"$set": bson.M{sourcePath(source): source}},
			)
		}
	}

	if err != nil {
		return derp.Wrap(err, location, "Saving RemoteProfile", profile.ActorID)
	}

	return nil
}

// remoteProfileFields returns the $set and $unset documents that store everything one read of the actor
// says.  Every field recommendableCriteria filters on must be written here, or the query never sees it.
func remoteProfileFields(profile *model.RemoteProfile, nowMillis int64) (bson.M, bson.M) {

	set := bson.M{
		"handle":        profile.Handle,
		"name":          profile.Name,
		"iconUrl":       profile.IconURL,
		"actorType":     profile.ActorType,
		"accountType":   profile.AccountType,
		"isBot":         profile.IsBot,
		"isLocked":      profile.IsLocked,
		"isSuspended":   profile.IsSuspended,
		"isMemorial":    profile.IsMemorial,
		"movedTo":       profile.MovedTo,
		"optOutMarkers": nonNil(profile.OptOutMarkers),
		"isOptedOut":    profile.IsOptedOut,
		"isUnavailable": false,
		"featuredTags":  nonNil(profile.FeaturedTags),
		"pinnedIds":     nonNil(profile.PinnedIDs),
		"languages":     nonNil(profile.Languages),
		"activeUntil":   profile.ActiveUntil,
		"fetchedDate":   profile.FetchedDate,
		"updateDate":    nowMillis,
	}

	// A consent flag the actor does not publish is removed, never stored as FALSE
	unset := bson.M{"unavailableCode": "", "unavailableCount": "", "lastLookedDate": ""}

	setOptionalBool(set, unset, vocab.PropertyTootDiscoverable, profile.Discoverable)
	setOptionalBool(set, unset, vocab.PropertyTootIndexable, profile.Indexable)
	setOptionalBool(set, unset, "canFeature", profile.CanFeature)
	setOptionalBool(set, unset, "searchable", profile.Searchable)

	// The FEP-5e53 signals are stored only while the actor publishes them, so a profile read before they
	// existed, or one that stopped refusing, matches recommendableCriteria's {isRobotsRefused: {$ne: true}}
	setTrueOnly(set, unset, "isRobotsRefused", profile.IsRobotsRefused)
	setTrueOnly(set, unset, "hasPrivacyControl", profile.HasPrivacyControl)

	if len(profile.Robots) > 0 {
		set["robots"] = profile.Robots
	} else {
		unset["robots"] = ""
	}

	return set, unset
}

// MarkRemoteProfileUnavailable records that an actor's server refused to serve it, on a profile that is
// already stored and holds no newer fetch.  It clears everything that shows or describes the account, as
// model.RemoteProfile.Redact does, and creates nothing: an account never stored has nothing to withdraw.
func MarkRemoteProfileUnavailable(ctx context.Context, collection data.Collection, actorID string, statusCode int, fetchedDate int64, nowMillis int64) error {

	const location = "queries.MarkRemoteProfileUnavailable"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{
		"actorId":     actorID,
		"deleteDate":  0,
		"fetchedDate": bson.M{"$lte": fetchedDate},
	}

	update := bson.M{"$inc": bson.M{"unavailableCount": 1}, "$set": bson.M{
		"isUnavailable":   true,
		"unavailableCode": statusCode,
		"handle":          "",
		"name":            "",
		"iconUrl":         "",
		"featuredTags":    []string{},
		"pinnedIds":       []string{},
		"languages":       []string{},
		"fetchedDate":     fetchedDate,
		"updateDate":      nowMillis,
	}}

	if _, err := mongoCollection.UpdateOne(ctx, filter, update); err != nil {
		return derp.Wrap(err, location, "Marking RemoteProfile unavailable", actorID)
	}

	return nil
}

// RemoteProfileMarkLooked records that someone looked at a profile that is still unavailable at `when`, without
// touching its fetch date, its miss count or what it says.  It is how a look at a gone account counts even when
// the request told nothing (a timeout, a 5xx), so the account goes behind the others in
// RemoteProfileGoneActors.  A profile that is no longer unavailable is left alone.
func RemoteProfileMarkLooked(ctx context.Context, collection data.Collection, actorID string, when int64) error {

	const location = "queries.RemoteProfileMarkLooked"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{"actorId": actorID, "deleteDate": 0, "isUnavailable": true}

	if _, err := mongoCollection.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"lastLookedDate": when}}); err != nil {
		return derp.Wrap(err, location, "Recording a look", actorID)
	}

	return nil
}

// RemoteProfileGoneActors returns the ids of stored profiles that count as gone (see model.RemoteProfile.IsGone)
// and were neither fetched nor looked at (see RemoteProfileMarkLooked) after `before`, the longest unread first.
// It is how the reader finds accounts worth looking at again.
func RemoteProfileGoneActors(ctx context.Context, collection data.Collection, before int64, limit int64) ([]string, error) {

	const location = "queries.RemoteProfileGoneActors"

	mongoCollection := mongoCollection(collection)

	if mongoCollection == nil {
		return nil, derp.Internal(location, "Collection is not a MongoDB collection")
	}

	filter := bson.M{
		"deleteDate":    0,
		"isUnavailable": true,
		"fetchedDate":   bson.M{"$lte": before},
		"$and": bson.A{
			bson.M{"lastLookedDate": bson.M{"$not": bson.M{"$gt": before}}},
			bson.M{"$or": bson.A{
				bson.M{"unavailableCode": http.StatusGone},
				bson.M{"unavailableCode": http.StatusNotFound, "unavailableCount": bson.M{"$gte": model.RemoteProfileGoneAfter}},
			}},
		},
	}

	findOptions := options.Find().SetSort(bson.D{{Key: "lastLookedDate", Value: 1}, {Key: "fetchedDate", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(limit).SetProjection(bson.M{"actorId": 1})
	cursor, err := mongoCollection.Find(ctx, filter, findOptions)

	if err != nil {
		return nil, derp.Wrap(err, location, "Finding gone profiles")
	}

	var rows []struct {
		ActorID string `bson:"actorId"`
	}

	if err := cursor.All(ctx, &rows); err != nil {
		return nil, derp.Wrap(err, location, "Reading gone profiles")
	}

	result := make([]string, 0, len(rows))

	for _, row := range rows {
		result = append(result, row.ActorID)
	}

	return result, nil
}

// sourcePath returns the field path of one source's entry
func sourcePath(source *model.RemoteProfileSource) string {
	return "sources." + model.RemoteProfileSourceKey(source.Name)
}

// setOptionalBool sets a tri-state flag, or unsets it when it is nil
func setOptionalBool(set bson.M, unset bson.M, name string, value *bool) {

	if value == nil {
		unset[name] = ""
		return
	}

	set[name] = *value
}

// setTrueOnly sets a flag that is stored only when TRUE, and unsets it otherwise
func setTrueOnly(set bson.M, unset bson.M, name string, value bool) {

	if value {
		set[name] = true
		return
	}

	unset[name] = ""
}

// nonNil returns an empty slice in place of nil, so the stored value is [] and never null
func nonNil(value []string) []string {

	if value == nil {
		return []string{}
	}

	return value
}
