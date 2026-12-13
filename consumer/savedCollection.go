package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// Time one run of each saved Collection task may take.  Neither runs inside a transaction: both write only
// single atomic updates and idempotent NewsItems, and the Member task waits on other servers, which can outlast
// MongoDB's 60-second transaction limit (the same reason TagFollowBackfill has its own session).
const (
	savedCollectionIndexTimeout  = 2 * time.Minute
	savedCollectionMemberTimeout = 3 * time.Minute
)

// SavedCollectionIndex picks the accounts that saved Collections feature and that are due for a read, and queues
// one SavedCollection-Member task for each.  The reader is on unless the domain turned it off.  With the
// switch off it queues nothing and reads nothing from other servers, but it still takes the posts of accounts no
// longer featured off the feeds that hold them, so withdrawn consent is honored after an operator turns the reader
// off.  With it on, a server where nobody saved a
// Collection and nothing is left to clean up writes nothing, queues nothing and asks no other server for anything
// (it only reads at most one row from each of three collections).  See service.CollectionReader.Index.
func SavedCollectionIndex(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.SavedCollectionIndex"

	reader := factory.CollectionReader()

	session, cancel, err := factory.Session(savedCollectionIndexTimeout)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening session"))
	}

	defer cancel()

	cycle, err := reader.Index(session)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Indexing saved Collection members"))
	}

	log.Info().
		Str("location", location).
		Int("members", cycle.Members).
		Int("due", cycle.Due).
		Int("queued", cycle.Queued).
		Int("skippedByCap", cycle.Skipped).
		Int("reconciled", cycle.Reconciled).
		Int("idleRows", cycle.Idle).
		Int("rechecked", cycle.Rechecked).
		Int("withdrawn", cycle.Withdrawn).
		Int("revived", cycle.Revived).
		Msg("Saved Collection reader cycle")

	return queue.Success()
}

// SavedCollectionMember reads one account's outbox for the Users whose saved Collections feature it.  The read's
// outcome, good or bad, is written to the account's own row, which also holds when to try again, so only a
// database fault is an Error and retried by the queue.  Everything else, a throttling host included, ends the
// task successfully: a retry minutes later would only hit the same host sooner (see service.CollectionReader).
func SavedCollectionMember(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.SavedCollectionMember"

	actorID := args.GetString("actorId")

	if actorID == "" {
		return queue.Failure(derp.BadRequest(location, "actorId is required"))
	}

	session, cancel, err := factory.Session(savedCollectionMemberTimeout)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening session"))
	}

	defer cancel()

	read, err := factory.CollectionReader().ReadMember(session, actorID)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Reading member", actorID))
	}

	// One line per account read, with counts only: no post, no User, no address of any User
	log.Info().
		Str("location", location).
		Bool("skipped", read.Skipped).
		Bool("failed", read.Failed).
		Int("seen", read.Seen).
		Int("kept", read.Kept).
		Int("saved", read.Saved).
		Dur("retryAfter", read.Delay).
		Msg("Saved Collection member read")

	return queue.Success()
}

// SavedCollectionReconcile takes the posts of accounts that a saved Collection no longer carries off the feeds of
// the Users who saved it.  The Recommends paths queue it when an account leaves a list or ends its consent.  It
// works from the list as it is when it runs, writes only soft deletes scoped to the savers, and is idempotent, so
// a retry or a second run changes nothing.  An invalid Collection id is permanent; a fault is retried.
func SavedCollectionReconcile(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.SavedCollectionReconcile"

	collectionID, ok := service.NormalizeCollectionID(args.GetString("collectionId"))

	if !ok {
		return queue.Failure(derp.BadRequest(location, "collectionId is required"))
	}

	session, cancel, err := factory.Session(savedCollectionIndexTimeout)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening session"))
	}

	defer cancel()

	removed, err := factory.SavedCollection().ReconcileCollection(session, collectionID)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Reconciling saved Collection", collectionID))
	}

	// Counts only, never a User
	log.Info().Str("location", location).Int64("removed", removed).Msg("Saved Collection reconcile")

	return queue.Success()
}
