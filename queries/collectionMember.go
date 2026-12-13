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

// collectionMemberChunk is how many actor ids one query names, so a large demand never builds one huge filter
const collectionMemberChunk = 1000

// leaseFree lists the two ways a row is free for the taking: it has no lease, or its lease has run out.  A lease
// is the Unix second until which one server owns the row.
func leaseFree(now int64) bson.A {
	return bson.A{
		bson.M{"leaseUntil": bson.M{"$exists": false}},
		bson.M{"leaseUntil": bson.M{"$lte": now}},
	}
}

// CollectionMemberKnown returns the subset of the actor ids that already have a row
func CollectionMemberKnown(ctx context.Context, collection data.Collection, actorIDs []string) (map[string]bool, error) {

	const location = "queries.CollectionMemberKnown"

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Invalid collection")
	}

	result := make(map[string]bool, len(actorIDs))

	for start := 0; start < len(actorIDs); start += collectionMemberChunk {

		chunk := actorIDs[start:min(start+collectionMemberChunk, len(actorIDs))]

		cursor, err := m.Find(ctx, bson.M{"actorId": bson.M{"$in": chunk}}, options.Find().SetProjection(bson.M{"actorId": 1}))

		if err != nil {
			return nil, derp.Wrap(err, location, "Finding rows")
		}

		var rows []struct {
			ActorID string `bson:"actorId"`
		}

		if err := cursor.All(ctx, &rows); err != nil {
			return nil, derp.Wrap(err, location, "Reading rows")
		}

		for _, row := range rows {
			result[row.ActorID] = true
		}
	}

	return result, nil
}

// CollectionMemberEnsure makes the row for an account if it has none, ready to be read at once.  It is one
// upsert, so two servers asking at the same moment make one row: the loser's insert hits the unique index on
// actorId, and that is the same answer, so it is not an error.
func CollectionMemberEnsure(ctx context.Context, collection data.Collection, actorID string, now int64) error {

	const location = "queries.CollectionMemberEnsure"

	m := mongoCollection(collection)

	if m == nil {
		return derp.Internal(location, "Invalid collection")
	}

	fresh := model.NewCollectionMember(actorID)

	update := bson.M{"$setOnInsert": bson.M{
		"_id":        fresh.CollectionMemberID,
		"status":     fresh.Status,
		"nextFetch":  now,
		"failures":   0,
		"createDate": now,
	}}

	if _, err := m.UpdateOne(ctx, bson.M{"actorId": actorID}, update, options.Update().SetUpsert(true)); err != nil {

		if mongo.IsDuplicateKeyError(err) {
			return nil
		}

		return derp.Wrap(err, location, "Making row")
	}

	return nil
}

// CollectionMemberDue returns the rows among the actor ids that may be read at `now`: not gone, past their
// backoff, and not held by a server.  Oldest nextFetch first, at most `limit` per chunk of ids, so the caller
// sorts the whole answer and takes what it needs.
func CollectionMemberDue(ctx context.Context, collection data.Collection, actorIDs []string, now int64, limit int64) ([]model.CollectionMember, error) {

	const location = "queries.CollectionMemberDue"

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Invalid collection")
	}

	result := make([]model.CollectionMember, 0)

	for start := 0; start < len(actorIDs); start += collectionMemberChunk {

		chunk := actorIDs[start:min(start+collectionMemberChunk, len(actorIDs))]

		filter := bson.M{
			"actorId":   bson.M{"$in": chunk},
			"status":    bson.M{"$ne": model.CollectionMemberStatusGone},
			"nextFetch": bson.M{"$lte": now},
			"$or":       leaseFree(now),
		}

		cursor, err := m.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "nextFetch", Value: 1}}).SetLimit(limit))

		if err != nil {
			return nil, derp.Wrap(err, location, "Finding due rows")
		}

		var rows []model.CollectionMember

		if err := cursor.All(ctx, &rows); err != nil {
			return nil, derp.Wrap(err, location, "Reading due rows")
		}

		result = append(result, rows...)
	}

	return result, nil
}

// CollectionMemberClaim takes the lease on one account for a read, and returns FALSE when it was not free to
// take: gone, not yet due, or held by another server.  The check and the write are one update, so of two servers
// claiming at once, exactly one gets TRUE.
func CollectionMemberClaim(ctx context.Context, collection data.Collection, actorID string, now int64, leaseUntil int64) (bool, error) {

	const location = "queries.CollectionMemberClaim"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"actorId":   actorID,
		"status":    bson.M{"$ne": model.CollectionMemberStatusGone},
		"nextFetch": bson.M{"$lte": now},
		"$or":       leaseFree(now),
	}

	result, err := m.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"leaseUntil": leaseUntil}})

	if err != nil {
		return false, derp.Wrap(err, location, "Claiming row")
	}

	return result.ModifiedCount == 1, nil
}

// CollectionMemberTake is how a Member task makes the row its own when it starts.  It sets a fresh lease and
// returns FALSE when the account is gone or is not due (it was read since, or its backoff has not run out).  It
// does not ask who holds the lease now: Index leased the row to queue this very task, and a task that waited out
// that lease must still be able to run.  Two reads of one account cannot overlap because one task at a time
// holds the account's queue signature, and a read ends long before a lease does.
func CollectionMemberTake(ctx context.Context, collection data.Collection, actorID string, now int64, leaseUntil int64) (bool, error) {

	const location = "queries.CollectionMemberTake"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{
		"actorId":   actorID,
		"status":    bson.M{"$ne": model.CollectionMemberStatusGone},
		"nextFetch": bson.M{"$lte": now},
	}

	result, err := m.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"leaseUntil": leaseUntil}})

	if err != nil {
		return false, derp.Wrap(err, location, "Taking row")
	}

	return result.MatchedCount == 1, nil
}

// CollectionMemberFinish writes the outcome of a read and lets go of the lease, but only while the caller still
// holds the lease it claimed with.  It returns FALSE when another server has taken the row since, in which case
// nothing is written and the caller drops its result.  `clear` names fields to remove along with the lease.
func CollectionMemberFinish(ctx context.Context, collection data.Collection, actorID string, leaseUntil int64, changes bson.M, clear bson.M) (bool, error) {

	const location = "queries.CollectionMemberFinish"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	filter := bson.M{"actorId": actorID, "leaseUntil": leaseUntil}
	unset := bson.M{"leaseUntil": ""}

	for field := range clear {
		unset[field] = ""
	}

	update := bson.M{"$set": changes, "$unset": unset}

	result, err := m.UpdateOne(ctx, filter, update)

	if err != nil {
		return false, derp.Wrap(err, location, "Finishing row")
	}

	return result.MatchedCount == 1, nil
}

// CollectionMemberDelete removes the row for an account, whatever its state.  The row is bookkeeping only, and the
// next cycle that wants the account makes a new one.
func CollectionMemberDelete(ctx context.Context, collection data.Collection, actorID string) error {

	const location = "queries.CollectionMemberDelete"

	m := mongoCollection(collection)

	if m == nil {
		return derp.Internal(location, "Invalid collection")
	}

	if _, err := m.DeleteOne(ctx, bson.M{"actorId": actorID}); err != nil {
		return derp.Wrap(err, location, "Deleting row")
	}

	return nil
}

// idleRows matches the rows that nothing has used since the cutoff (Unix seconds): made before it, last read
// before it (or never), and not held by a server right now.  Whether anyone still wants the account is the
// caller's question.
func idleRows(cutoff int64, now int64) bson.M {
	return bson.M{
		"createDate": bson.M{"$lt": cutoff},
		"$and": bson.A{
			bson.M{"$or": bson.A{
				bson.M{"lastFetched": bson.M{"$exists": false}},
				bson.M{"lastFetched": bson.M{"$lt": cutoff}},
			}},
			bson.M{"$or": leaseFree(now)},
		},
	}
}

// CollectionMemberIdle returns one page of the idle rows' accounts, in id order, starting after `after`, and the
// id to continue from.  The caller reads pages until it has seen enough, so one cycle never walks a huge table.
func CollectionMemberIdle(ctx context.Context, collection data.Collection, cutoff int64, now int64, after primitive.ObjectID, limit int64) ([]string, primitive.ObjectID, error) {

	const location = "queries.CollectionMemberIdle"

	m := mongoCollection(collection)

	if m == nil {
		return nil, after, derp.Internal(location, "Invalid collection")
	}

	filter := idleRows(cutoff, now)

	if !after.IsZero() {
		filter["_id"] = bson.M{"$gt": after}
	}

	cursor, err := m.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(limit).SetProjection(bson.M{"actorId": 1}))

	if err != nil {
		return nil, after, derp.Wrap(err, location, "Finding idle rows")
	}

	var rows []struct {
		ID      primitive.ObjectID `bson:"_id"`
		ActorID string             `bson:"actorId"`
	}

	if err := cursor.All(ctx, &rows); err != nil {
		return nil, after, derp.Wrap(err, location, "Reading idle rows")
	}

	result := make([]string, 0, len(rows))

	for _, row := range rows {
		result = append(result, row.ActorID)
		after = row.ID
	}

	return result, after, nil
}

// CollectionMemberDeleteIdle deletes the rows of the named accounts, but only while each is still idle by the
// same test CollectionMemberIdle used.  A row that was read or claimed since the caller looked stays.  It returns
// how many rows were deleted.
func CollectionMemberDeleteIdle(ctx context.Context, collection data.Collection, actorIDs []string, cutoff int64, now int64) (int64, error) {

	const location = "queries.CollectionMemberDeleteIdle"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	var total int64

	for start := 0; start < len(actorIDs); start += collectionMemberChunk {

		chunk := actorIDs[start:min(start+collectionMemberChunk, len(actorIDs))]
		filter := idleRows(cutoff, now)
		filter["actorId"] = bson.M{"$in": chunk}

		result, err := m.DeleteMany(ctx, filter)

		if err != nil {
			return total, derp.Wrap(err, location, "Deleting idle rows")
		}

		total += result.DeletedCount
	}

	return total, nil
}
