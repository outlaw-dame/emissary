package service

import (
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskRecommendationFollowMove replaces an account that moved with its new address on every Recommends list
// that names it (args: hostname, actorId, and after, the id of the last row the run before it finished)
const TaskRecommendationFollowMove = "Recommendation-FollowMove"

// recommendationMoveMaxRows is the most rows one run of the task moves (a variable only so a test can lower it).  An account named on more lists than
// this is finished by a follow-up run that starts where this one stopped, so no run grows with the data.
var recommendationMoveMaxRows int64 = 200

// TargetClaimsActor reports whether the target actor's `alsoKnownAs` back-references the moving actor, which
// is the target's proof of consent to receive the Move.  `alsoKnownAs` may be a single value or a list; a
// bare-string alias is read from its String(), an object alias from its ID().
func TargetClaimsActor(target streams.Document, actorURL string) bool {

	for alias := range target.Get("alsoKnownAs").Range() {

		value := alias.ID()

		if value == "" {
			value = alias.String()
		}

		if value == actorURL {
			return true
		}
	}

	return false
}

// recommendationMoveMaxRetries is how many delayed retries follow a first run that found the new account not yet
// listing the old one.  A run that is still refused after the last one is a permanent failure.
const recommendationMoveMaxRetries = 4

// recommendationMoveRetryBase is the wait before the first retry.  Each retry waits twice as long as the one
// before (15m, 30m, 1h, 2h), so the last one lands a little under four hours after the first run.
const recommendationMoveRetryBase = 15 * time.Minute

// errMoveNotAgreedYet marks the one refusal that time can fix: the old account says it moved, and the new one
// has not yet published the old one in `alsoKnownAs`.  Accounts publish the two halves a little apart.
var errMoveNotAgreedYet = errors.New("the new account does not list the old one yet")

// IsMoveNotAgreedYet reports whether a failed verification was only the new account not listing the old one yet
func IsMoveNotAgreedYet(err error) bool {
	return errors.Is(err, errMoveNotAgreedYet)
}

// moveRetryDelay returns how long to wait before retry number `attempt` (1 is the first), doubling each time,
// plus or minus 20% so that many accounts that moved together do not all come back at the same moment.
func moveRetryDelay(attempt int) time.Duration {

	attempt = min(max(attempt, 1), recommendationMoveMaxRetries)
	delay := recommendationMoveRetryBase << (attempt - 1)

	factor := 0.8 + (rand.Float64() * 0.4) // #nosec G404 -- spreads retries, not a secret

	return time.Duration(float64(delay) * factor)
}

/******************************************
 * Learning of a move
 ******************************************/

// QueueFollowMove queues the replacement of an account that moved, but only when some list names it, so the
// paths that learn of a move on every profile read cost one indexed lookup when nobody lists the account.  It
// asks nothing of the caller's data: the task is given only the old account, and decides for itself, from the
// accounts' own documents, whether the move is real.  A failure is reported and nothing is queued: the next
// time the move is learned of, this runs again.
func (service *Recommendation) QueueFollowMove(session data.Session, oldActorID string) {

	const location = "service.Recommendation.QueueFollowMove"

	if !isActorURL(oldActorID) {
		return
	}

	rows, err := service.Query(session,
		exp.Equal("actorId", oldActorID).AndEqual("removedDate", 0),
		option.Fields("_id"), option.MaxRows(1))

	if err != nil {
		derp.Report(derp.Wrap(err, location, "Looking for lists that name the account"))
		return
	}

	if len(rows) > 0 {
		service.publishFollowMove(session, oldActorID, primitive.NilObjectID, 0)
	}
}

// publishFollowMove queues one run of the task.  The first run for an account is signed by the account alone,
// so a burst of reads that all learn of the move queue one task; a later run is signed with where it starts,
// because the run that queues it is still active and holds the first signature.  A retry (attempt above zero)
// waits first, and is signed with its attempt number so each step of one chain runs once.
func (service *Recommendation) publishFollowMove(session data.Session, oldActorID string, after primitive.ObjectID, attempt int) {

	args := mapof.Any{
		"hostname": service.hostname(),
		"actorId":  oldActorID,
	}

	signature := TaskRecommendationFollowMove + ":" + service.hostname() + ":" + oldActorID

	if !after.IsZero() {
		args["after"] = after.Hex()
		signature += ":" + after.Hex()
	}

	options := make([]queue.TaskOption, 0, 2)

	if attempt > 0 {
		args["attempt"] = attempt
		signature += ":retry:" + strconv.Itoa(attempt)
		options = append(options, queue.WithDelaySeconds(int(moveRetryDelay(attempt).Seconds())))
	}

	options = append(options, queue.WithSignature(signature))

	postcommit.Publish(session, service.queue, TaskRecommendationFollowMove, args, options...)
}

/******************************************
 * Verifying a move
 ******************************************/

// VerifyMove reads an account's own document, fresh, and returns the address it says it moved to, once that
// address has agreed.  Both halves of the link must hold: the old account says `movedTo` the new address, and
// the new account, an actor of its own with no move of its own, lists the old one in `alsoKnownAs`.  Either
// half alone is something anyone could publish about someone else's account, so neither moves anything.
//
// Nothing here trusts a queued argument or a Move activity: both documents are read through the client the
// caller passes, skipping its cache.  A document that cannot be read comes back as the client's error, so the
// caller can tell a server that is busy (retry) from one that refused (give up).  A move that is not real is a
// 403.
func VerifyMove(client streams.Client, oldActorID string) (string, error) {

	const location = "service.VerifyMove"

	old, err := LoadMoveDocument(client, oldActorID)

	if err != nil {
		return "", derp.Wrap(err, location, "Loading the old account", oldActorID)
	}

	// RULE: The document must be the account's own.  A redirect or a proxy could otherwise answer for another actor.
	if !old.IsActor() || (old.ID() != oldActorID) {
		return "", derp.Forbidden(location, "The old account's document is not that account's own", oldActorID)
	}

	return verifyMoveTarget(client, oldActorID, movedToOf(old))
}

// MoveDocumentMinAge is the shortest time between two forced reads of one account's document from its own
// server while a move is being verified.  The cache is keyed by address, so this is a limit per target that
// holds across every sender: a hostile server that sends a thousand Moves at one target, or a thousand servers
// that each send one, cost that target at most one request per interval.  It is half the cache's default
// cooldown (one minute, which exists because a remote peer can provoke a forced reload), so it doubles what a
// peer can make us fetch from one target.  The shorter floor is there because an account publishes its `movedTo`
// or `alsoKnownAs` and then the Move a little later; a copy read more than this long ago is not judged.
const MoveDocumentMinAge = 30 * time.Second

// MoveReloadBudgetPerMinute is the most forced reads of move documents this process makes in one minute, across
// all targets.  MoveDocumentMinAge bounds one target; this bounds a peer that names many.  Past it, a load is
// answered by the cache like any other (a copy it already holds is used, and it refreshes only on the cache's
// default cooldown), so verification degrades to the older, slower rule and still works.
const MoveReloadBudgetPerMinute = 60

// moveReloadBudget counts forced reads in a one minute window.  It is per process; each server of a cluster
// has its own, which is the same scope as the cache's cooldown being checked by each.
type moveReloadBudget struct {
	mutex  sync.Mutex
	window time.Time
	used   int
}

// allow returns TRUE, and counts the read, while the window has budget left
func (budget *moveReloadBudget) allow(now time.Time) bool {

	budget.mutex.Lock()
	defer budget.mutex.Unlock()

	if now.Sub(budget.window) >= time.Minute {
		budget.window = now
		budget.used = 0
	}

	if budget.used >= MoveReloadBudgetPerMinute {
		return false
	}

	budget.used++
	return true
}

// moveReloads is the process's budget, and moveReloadClock is its clock (a variable so a test can move it)
var (
	moveReloads     moveReloadBudget
	moveReloadClock = time.Now
)

// LoadMoveDocument reads an account's own document for verifying a move, skipping the cached copy unless
// that copy was read within MoveDocumentMinAge, and while this process has forced reads left in its budget.
// The fresh copy replaces the cached one.
func LoadMoveDocument(client streams.Client, actorID string) (streams.Document, error) {

	if !moveReloads.allow(moveReloadClock()) {
		return client.Load(actorID)
	}

	return client.Load(actorID, ascache.WithWriteOnly(), ascache.WithMinAge(MoveDocumentMinAge))
}

// recommendationMoveMaxHops is the most moves one verification follows.  An account that moved to an account
// that has already moved on is followed to where it ended up, but a long trail or a loop cannot cost a run
// more than this many reads.
const recommendationMoveMaxHops = 3

// verifyMoveTarget is the second half of VerifyMove: given where the old account says it went, it reads that
// account and checks that it agrees.  When that account has moved on too, the same check is made of the next
// hop, up to recommendationMoveMaxHops, and the last account in the trail is returned.  Every hop must be
// confirmed by the account it names (`alsoKnownAs` back to the one before), so a trail anyone could have
// forged from one side stops where the agreement stops.
func verifyMoveTarget(client streams.Client, oldActorID string, newActorID string) (string, error) {

	const location = "service.verifyMoveTarget"

	seen := map[string]bool{oldActorID: true}
	from := oldActorID

	for range recommendationMoveMaxHops {

		// RULE: A loop, or an address that is not an account's, ends the trail
		if !isActorURL(newActorID) || seen[newActorID] {
			return "", derp.Forbidden(location, "The account has not moved to another account", from, newActorID)
		}

		seen[newActorID] = true

		target, err := LoadMoveDocument(client, newActorID)

		if err != nil {
			return "", derp.Wrap(err, location, "Loading the new account", newActorID)
		}

		if !target.IsActor() || (target.ID() != newActorID) {
			return "", derp.Forbidden(location, "The new account's document is not that account's own", newActorID)
		}

		if !TargetClaimsActor(target, from) {
			refusal := derp.Forbidden(location, "The new account does not claim the old one in alsoKnownAs", from, newActorID)
			refusal.WrappedValue = errMoveNotAgreedYet
			return "", refusal
		}

		next := movedToOf(target)

		if next == "" {
			return newActorID, nil
		}

		from, newActorID = newActorID, next
	}

	return "", derp.Forbidden(location, "The trail of moves is too long", oldActorID)
}

// movedToOf returns the address an actor says it moved to, or "".  The value may be a bare URL or an object.
func movedToOf(actor streams.Document) string {

	movedTo := actor.Get("movedTo")
	value := movedTo.ID()

	if value == "" {
		value = movedTo.String()
	}

	return strings.TrimSpace(value)
}

// ResolveMove returns the verified new address of an account that moved.  A local account's own record is the
// authority on where it went (User.MovedTo); any other account is read from its own server.  The new account
// is read either way, because only it can consent to receiving the old one's place.
func (service *Recommendation) ResolveMove(session data.Session, oldActorID string) (string, error) {

	const location = "service.Recommendation.ResolveMove"

	if service.appClient == nil {
		return "", derp.Internal(location, "No client to read accounts with")
	}

	client := service.appClient()

	if !service.isLocal(oldActorID) {
		return VerifyMove(client, oldActorID)
	}

	userID, err := service.userService.ParseProfileURL(session, oldActorID)

	if err != nil {
		return "", derp.Forbidden(location, "No account here has that address", oldActorID)
	}

	user := model.NewUser()

	if err := service.userService.LoadByID(session, userID, &user); err != nil {
		return "", derp.Wrap(err, location, "Loading the old account", userID)
	}

	return verifyMoveTarget(client, oldActorID, strings.TrimSpace(user.MovedTo))
}

/******************************************
 * Following a move
 ******************************************/

// FollowMoveRun is one run of the task: it verifies the move, then replaces the old account with the new one on
// up to recommendationMoveMaxRows lists, starting after the row `after` (zero for the first run).  When more
// lists remain it queues the run that picks up there.  Running it again, or after a crash part way, changes
// nothing that is already done.
//
// `attempt` counts the delayed retries already made (zero for a first run).  When the new account does not
// list the old one yet, the run queues the next retry and ends without error, up to recommendationMoveMaxRetries
// times; after that the refusal is final.  A forged move therefore costs at most the first run plus that many
// retries, each reading the two accounts, and changes nothing.
func (service *Recommendation) FollowMoveRun(session data.Session, oldActorID string, after primitive.ObjectID, attempt int) error {

	const location = "service.Recommendation.FollowMoveRun"

	// RULE: The task's argument is read from a queue, and it decides which address is fetched, so it must be an address
	if !isActorURL(oldActorID) {
		return derp.BadRequest(location, "A move needs the http or https URL of an account", oldActorID)
	}

	newActorID, err := service.ResolveMove(session, oldActorID)

	if err != nil {

		if IsMoveNotAgreedYet(err) && (attempt < recommendationMoveMaxRetries) {
			log.Debug().Str("actor", oldActorID).Int("attempt", attempt).Msg("The new account does not list the moved one yet; trying again later")
			service.publishFollowMove(session, oldActorID, after, max(attempt, 0)+1)
			return nil
		}

		return derp.Wrap(err, location, "Verifying the move", oldActorID)
	}

	next, err := service.FollowMove(session, oldActorID, newActorID, after)

	if !next.IsZero() {
		service.publishFollowMove(session, oldActorID, next, 0)
	}

	return err
}

// FollowMove replaces the old account with the new one on the lists that name the old one, for a move the
// caller has already verified (see VerifyMove); it never checks the move itself.  It handles up to
// recommendationMoveMaxRows rows in _id order after `after`, and returns the id to continue after, or zero
// when this run reached the end.
//
// Each list is its own owner's, and every write names that owner, so one list's decision never touches
// another's.  For each row:
//   - A row the old account removed itself from stays as it is, and nothing is added for the new one: the
//     account said it did not want to be on that list.
//   - A list that already has the new account (or that the new account removed itself from) only loses the old row.
//   - A list whose owner is no longer a publication, or that the new account cannot be put on, keeps the old
//     row untouched.  The row is already hidden as ineligible, and nothing is lost.
//   - Otherwise the new row is written first, with the old row's rank and note, and then the old row goes.  A
//     crash between the two leaves a pair that the next run finishes.
//
// The new row does NOT inherit the old one's consent.  The consent named the old account, so it is asked for
// again, through the same path as any new row, and the row is not shown until it is given.
func (service *Recommendation) FollowMove(session data.Session, oldActorID string, newActorID string, after primitive.ObjectID) (primitive.ObjectID, error) {

	const location = "service.Recommendation.FollowMove"

	if (oldActorID == newActorID) || !isActorURL(oldActorID) || !isActorURL(newActorID) {
		return primitive.NilObjectID, derp.BadRequest(location, "A move needs two different accounts", oldActorID, newActorID)
	}

	target, err := service.resolveTarget(session, newActorID)

	if err != nil {
		return primitive.NilObjectID, derp.Wrap(err, location, "Resolving the new account", newActorID)
	}

	rows, err := service.Query(session,
		exp.Equal("actorId", oldActorID).AndGreaterThan("_id", after),
		option.SortAsc("_id"), option.MaxRows(recommendationMoveMaxRows))

	if err != nil {
		return primitive.NilObjectID, derp.Wrap(err, location, "Querying Recommendations", oldActorID)
	}

	var firstError error
	changed := make([]primitive.ObjectID, 0)

	for _, row := range rows {

		moved, err := service.moveRow(session, row, target)

		if err != nil {

			// One bad row does not hold the others back; the run fails at the end, and its retry finds the rest done
			derp.Report(derp.Wrap(err, location, "Moving a Recommendation", row.RecommendationID))

			if firstError == nil {
				firstError = err
			}

			continue
		}

		if moved {
			changed = append(changed, row.UserID)
		}
	}

	// The old account's stored posts leave every saved copy of these lists, and each owner's actor is rebuilt
	for _, ownerID := range changed {
		service.refreshOwner(session, ownerID)
		service.ReconcileOwnerIfSaved(session, ownerID)
	}

	next := primitive.NilObjectID

	if int64(len(rows)) >= recommendationMoveMaxRows {
		next = rows[len(rows)-1].RecommendationID
	}

	return next, firstError
}

// moveRow handles one old row of FollowMove.  It returns TRUE when the list changed.
func (service *Recommendation) moveRow(session data.Session, row model.Recommendation, target recommendTarget) (bool, error) {

	const location = "service.Recommendation.moveRow"

	// RULE: The old account left this list itself.  The row stays as the record of that.
	if row.IsRemoved() {
		return false, nil
	}

	owner := model.NewUser()

	if err := service.userService.LoadByID(session, row.UserID, &owner); err != nil {

		if derp.IsNotFound(err) {
			return false, nil // A deleted owner's rows go with the owner (DeleteByUserID)
		}

		return false, derp.Wrap(err, location, "Loading the owner", row.UserID)
	}

	if !owner.IsPublication() {
		return false, nil
	}

	// A list that already has the new account, or that it removed itself from, only gives up the old row
	retireOnly, present, err := service.hasOrRefusedAccount(session, owner.UserID, target.ActorID)

	if err != nil {
		return false, derp.Wrap(err, location, "Checking the owner's list", row.UserID)
	}

	if !retireOnly {

		// A new account the owner could not add today is not added; the old row stays, hidden
		if err := checkRecommendable(&owner, target); err != nil {
			log.Debug().Err(err).Str("owner", owner.UserID.Hex()).Str("actor", target.ActorID).Msg("A moved account cannot be put on a list")
			return false, nil
		}

		if service.beforeMoveInsert != nil {
			service.beforeMoveInsert()
		}

		// The unique index refuses a second live row, so a row another run just wrote counts as already there
		if _, err := service.insertRow(session, &owner, target, row.Note, row.Rank); err != nil && !derp.IsConflict(err) {
			return false, derp.Wrap(err, location, "Adding the new account", row.UserID)
		}

	} else if present && (target.LocalUser != nil) {

		// The new row may have been saved by a run whose notification then failed, and the old row stayed so this run
		// could finish.  The notification is one per pair of accounts and silent when repeated, so sending it again
		// is safe, and the old row is not retired until it has gone out.
		if err := service.notificationService.NotifyRecommend(session, target.LocalUser, &owner); err != nil {
			return false, derp.Wrap(err, location, "Notifying the recommended User", row.UserID)
		}
	}

	if err := service.retireRow(session, &owner, &row); err != nil {
		return false, derp.Wrap(err, location, "Removing the old account", row.UserID)
	}

	return true, nil
}

// hasOrRefusedAccount reports whether an owner's list needs nothing added for an account: the account removed
// itself from the list, or the list already holds it.  `present` is TRUE only for the second, when a live row exists.
func (service *Recommendation) hasOrRefusedAccount(session data.Session, ownerID primitive.ObjectID, actorID string) (done bool, present bool, err error) {

	removed, err := service.removedFromList(session, ownerID, actorID)

	if err != nil || removed {
		return removed, false, err
	}

	existing := model.NewRecommendation()

	if err := service.LoadByActor(session, ownerID, actorID, &existing); err != nil {

		if derp.IsNotFound(err) {
			return false, false, nil
		}

		return false, false, err
	}

	return true, true, nil
}

// retireRow takes one row off its owner's list because the account it names moved.  The write names the owner,
// the row, and the account, so it can touch nothing else.
func (service *Recommendation) retireRow(session data.Session, owner *model.User, row *model.Recommendation) error {

	const location = "service.Recommendation.retireRow"

	service.withdrawLocalStamp(session, owner.UserID, row)

	if err := service.retractNotification(session, owner.UserID, row.ActorID); err != nil {
		return derp.Wrap(err, location, "Retracting notification", row.RecommendationID)
	}

	criteria := exp.Equal("_id", row.RecommendationID).AndEqual("userId", owner.UserID).AndEqual("actorId", row.ActorID)

	if err := service.collection(session).HardDelete(criteria); err != nil {
		return derp.Wrap(err, location, "Deleting Recommendation", row.RecommendationID)
	}

	return nil
}
