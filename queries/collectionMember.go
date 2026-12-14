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

// collectionMemberDuePage is how many due rows one query reads while CollectionMemberDue looks for accounts it may admit
const collectionMemberDuePage = 200

// collectionMemberDuePages bounds the queries one chunk of ids may cost, so a table with a great many due rows
// is never walked end to end in one cycle
const collectionMemberDuePages = 25

// CollectionMemberDue returns the rows among the actor ids that may be read at `now`: not gone, past their
// backoff, and not held by a server.  It walks them oldest nextFetch first and admits at most `limit` per
// chunk of ids, and no more than `perHost` from any one server (`hostOf` names a row's server), so a server
// with a great many due accounts cannot fill the answer and hide the rest.  The walk is paged by key and
// bounded, so what it skips costs reads, not rows held in memory.  The caller sorts the whole answer and takes
// what it needs.
func CollectionMemberDue(ctx context.Context, collection data.Collection, actorIDs []string, now int64, limit int64, perHost int, hostOf func(actorID string) string) ([]model.CollectionMember, error) {

	const location = "queries.CollectionMemberDue"

	m := mongoCollection(collection)

	if m == nil {
		return nil, derp.Internal(location, "Invalid collection")
	}

	result := make([]model.CollectionMember, 0)
	counts := make(map[string]int)

	for start := 0; start < len(actorIDs); start += collectionMemberChunk {

		chunk := actorIDs[start:min(start+collectionMemberChunk, len(actorIDs))]
		admitted := int64(0)
		after := bson.M{}

		for page := 0; (page < collectionMemberDuePages) && (admitted < limit); page++ {

			filter := bson.M{
				"actorId":   bson.M{"$in": chunk},
				"status":    bson.M{"$ne": model.CollectionMemberStatusGone},
				"nextFetch": bson.M{"$lte": now},
				"$and":      bson.A{bson.M{"$or": leaseFree(now)}},
			}

			// Continue after the last row of the previous page, in (nextFetch, _id) order
			if len(after) > 0 {
				filter["$and"] = append(filter["$and"].(bson.A), bson.M{"$or": bson.A{
					bson.M{"nextFetch": bson.M{"$gt": after["nextFetch"]}},
					bson.M{"nextFetch": after["nextFetch"], "_id": bson.M{"$gt": after["_id"]}},
				}})
			}

			cursor, err := m.Find(ctx, filter, options.Find().SetSort(bson.D{{Key: "nextFetch", Value: 1}, {Key: "_id", Value: 1}}).SetLimit(collectionMemberDuePage))

			if err != nil {
				return nil, derp.Wrap(err, location, "Finding due rows")
			}

			var rows []model.CollectionMember

			if err := cursor.All(ctx, &rows); err != nil {
				return nil, derp.Wrap(err, location, "Reading due rows")
			}

			for _, row := range rows {

				host := hostOf(row.ActorID)

				if (admitted >= limit) || (counts[host] >= perHost) {
					continue
				}

				counts[host]++
				admitted++
				result = append(result, row)
			}

			if len(rows) < collectionMemberDuePage {
				break
			}

			last := rows[len(rows)-1]
			after = bson.M{"nextFetch": last.NextFetch, "_id": last.CollectionMemberID}
		}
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

	// The claim is Index's, to queue a task: no task owns the row yet
	result, err := m.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"leaseUntil": leaseUntil}, "$unset": bson.M{"leaseOwner": ""}})

	if err != nil {
		return false, derp.Wrap(err, location, "Claiming row")
	}

	return result.ModifiedCount == 1, nil
}

// CollectionMemberTake is how a Member task makes the row its own when it starts.  It sets a fresh lease under
// the task's own `owner` token and returns FALSE when the account is gone, is not due (it was read since, or its
// backoff has not run out), or is held by another task.  The row Index leased to queue this very task is free to
// take, because no task owns it yet, and so is one whose lease has run out, so a task that waited past Index's
// lease still runs.  A row some task has taken and not finished is not: a second copy of the task (after a lock
// expiry, say) finds it held and does nothing, and only the token's owner can finish the row.
func CollectionMemberTake(ctx context.Context, collection data.Collection, actorID string, now int64, leaseUntil int64, owner string) (bool, error) {

	const location = "queries.CollectionMemberTake"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	if owner == "" {
		return false, derp.Internal(location, "A lease needs an owner")
	}

	filter := bson.M{
		"actorId":   actorID,
		"status":    bson.M{"$ne": model.CollectionMemberStatusGone},
		"nextFetch": bson.M{"$lte": now},
		"$or": bson.A{
			bson.M{"leaseUntil": bson.M{"$exists": false}},
			bson.M{"leaseUntil": bson.M{"$lte": now}},
			bson.M{"leaseOwner": bson.M{"$exists": false}},
		},
	}

	result, err := m.UpdateOne(ctx, filter, bson.M{"$set": bson.M{"leaseUntil": leaseUntil, "leaseOwner": owner}})

	if err != nil {
		return false, derp.Wrap(err, location, "Taking row")
	}

	return result.MatchedCount == 1, nil
}

// CollectionMemberFinish writes the outcome of a read and lets go of the lease, but only while the caller still
// holds the lease it took under its `owner` token.  It returns FALSE when another task has taken the row since,
// in which case nothing is written and the caller drops its result.  With no changes it only lets go of the
// lease, so the row stays as it was and is due again.
//
// `rewoundAt` is the row's RewoundAt as the read saw it when it started.  The stop point (newestPublished and
// newestId) in `changes` is written only if a rewind has not touched the row since, so a read that began before a
// new save cannot put back the stop point the save cleared.  Everything else in `changes` is written regardless.
func CollectionMemberFinish(ctx context.Context, collection data.Collection, actorID string, owner string, rewoundAt int64, changes bson.M) (bool, error) {

	const location = "queries.CollectionMemberFinish"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	// A row nobody owns is never finished
	if owner == "" {
		return false, nil
	}

	filter := bson.M{"actorId": actorID, "leaseOwner": owner}

	// The stop point goes first, as its own atomic check-and-set on the rewind counter.  A rewind that lands
	// after it clears what it wrote, which is right, and one that landed before makes the filter miss.  The lease
	// is part of the filter, so a task that lost the row writes nothing here either.
	stop := bson.M{}

	for _, key := range []string{"newestPublished", "newestId"} {
		if value, found := changes[key]; found {
			stop[key] = value
		}
	}

	if len(stop) > 0 {

		stopFilter := bson.M{"actorId": actorID, "leaseOwner": owner, "rewoundAt": rewoundAtIs(rewoundAt)}

		if _, err := m.UpdateOne(ctx, stopFilter, bson.M{"$set": stop}); err != nil {
			return false, derp.Wrap(err, location, "Writing stop point")
		}

		rest := make(bson.M, len(changes))

		for key, value := range changes {
			if _, isStop := stop[key]; !isStop {
				rest[key] = value
			}
		}

		changes = rest
	}

	update := bson.M{"$unset": bson.M{"leaseUntil": "", "leaseOwner": ""}}

	// An empty change set lets go of the lease and writes nothing else, and some servers refuse an empty $set
	if len(changes) > 0 {
		update["$set"] = changes
	}

	result, err := m.UpdateOne(ctx, filter, update)

	if err != nil {
		return false, derp.Wrap(err, location, "Finishing row")
	}

	return result.MatchedCount == 1, nil
}

// rewoundAtIs matches a row whose RewoundAt is the given value, where a row that was never rewound has none
func rewoundAtIs(rewoundAt int64) any {

	if rewoundAt == 0 {
		return bson.M{"$in": bson.A{nil, int64(0)}} // null matches a missing field
	}

	return rewoundAt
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

// collectionMemberRewindChunk is how many accounts one rewind update names, so a long list never makes one huge filter
const collectionMemberRewindChunk = 500

// CollectionMemberRewind clears the stop point of each named account's row, so the next read of the account starts
// from its newest post again, and stamps the row with `now` (Unix seconds) in RewoundAt.  A read that started
// before the stamp will not write its own stop point over the cleared one (see CollectionMemberFinish).  It touches
// nothing else: not the lease, not the wait before the next read, and not the failure count, so a host that is
// failing keeps its backoff.  Accounts without a row are skipped, because a new row has no stop point to begin with.
//
// A row that was rewound less than `cooldown` seconds ago is skipped, so saving and unsaving over and over cannot
// keep every read of the account a full one.  It returns how many rows it changed.
func CollectionMemberRewind(ctx context.Context, collection data.Collection, actorIDs []string, now int64, cooldown int64) (int64, error) {

	const location = "queries.CollectionMemberRewind"

	m := mongoCollection(collection)

	if m == nil {
		return 0, derp.Internal(location, "Invalid collection")
	}

	var changed int64

	for start := 0; start < len(actorIDs); start += collectionMemberRewindChunk {

		chunk := actorIDs[start:min(start+collectionMemberRewindChunk, len(actorIDs))]
		filter := bson.M{
			"actorId": bson.M{"$in": chunk},
			"$or": bson.A{
				bson.M{"rewoundAt": bson.M{"$exists": false}},
				bson.M{"rewoundAt": bson.M{"$lte": now - cooldown}},
			},
		}
		update := bson.M{"$unset": bson.M{"newestPublished": "", "newestId": ""}, "$set": bson.M{"rewoundAt": now}}

		result, err := m.UpdateMany(ctx, filter, update)

		if err != nil {
			return changed, derp.Wrap(err, location, "Clearing stop points")
		}

		changed += result.ModifiedCount
	}

	return changed, nil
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

// CollectionMemberAny returns TRUE when any account has a row, whoever wants it now.  It is one read of at most one row.
func CollectionMemberAny(ctx context.Context, collection data.Collection) (bool, error) {

	const location = "queries.CollectionMemberAny"

	m := mongoCollection(collection)

	if m == nil {
		return false, derp.Internal(location, "Invalid collection")
	}

	found, err := hasDocument(ctx, m, bson.M{}, "")

	if err != nil {
		return false, derp.Wrap(err, location, "Finding rows")
	}

	return found, nil
}
