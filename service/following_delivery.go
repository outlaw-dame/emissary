package service

import (
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/convert"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskUndoFollow is the queue task that holds an Undo of a Follow until the Follow itself has been delivered
const TaskUndoFollow = "UndoFollow"

// FollowDeliveryTokenArgument is the name of the task argument that carries the token of a Follow's send, so the
// report of its delivery can be matched to that send.  It rides on the Follow's fan-out task and on each delivery
// task, and stays on this server: the fan-out (consumer.SendFollowToAllRecipients) takes it out of the activity
// before the activity is serialized, so remote servers never see it.  It is never stored on the Following.
const FollowDeliveryTokenArgument = "emissaryDeliveryToken"

// followUndoSettle is how many seconds a delivered Follow gets to be processed by the remote server before an
// Undo for it may go out.  The two are separate queue tasks, and a server that handles the Undo first has no
// Follow to cancel, so it keeps the Follow that is processed next.
const followUndoSettle = int64(30)

// followUndoMaxHold is the longest, in seconds, that an Undo waits for its Follow to finish.  The Follow's own
// retries back off for hours, so this is a ceiling for when nothing ever reports the outcome (a queue that lost
// the task, a restart), and not the normal case.  An unfollow is never held back longer than this.
const followUndoMaxHold = int64(6 * 60 * 60)

// followUndoMinRecheck and followUndoMaxRecheck bound how long a held Undo sleeps between looks at its Follow.
// The wait doubles each time, from the first look to the last.
const (
	followUndoMinRecheck = 15 * time.Second
	followUndoMaxRecheck = 10 * time.Minute
)

// followDeliveries records where the Follow for each Following stands.  The real one is MongoDB, and a test
// swaps in memory.
type followDeliveries interface {
	queued(session data.Session, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) error
	finished(session data.Session, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) (bool, error)
	state(session data.Session, userID primitive.ObjectID, followingID primitive.ObjectID) (queued int64, settled int64, err error)
}

// mongoFollowDeliveries keeps delivery records in the FollowDelivery collection
type mongoFollowDeliveries struct{}

func (mongoFollowDeliveries) collection(session data.Session) data.Collection {
	return session.Collection(queries.CollectionFollowDelivery)
}

func (store mongoFollowDeliveries) queued(session data.Session, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) error {
	return queries.FollowDeliveryQueued(session.Context(), store.collection(session), userID, followingID, token, now)
}

func (store mongoFollowDeliveries) finished(session data.Session, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) (bool, error) {
	return queries.FollowDeliveryFinished(session.Context(), store.collection(session), userID, followingID, token, now)
}

func (store mongoFollowDeliveries) state(session data.Session, userID primitive.ObjectID, followingID primitive.ObjectID) (int64, int64, error) {
	return queries.FollowDeliveryState(session.Context(), store.collection(session), userID, followingID)
}

// deliveryStore returns where delivery records live
func (service *Following) deliveryStore() followDeliveries {

	if service.deliveries == nil {
		return mongoFollowDeliveries{}
	}

	return service.deliveries
}

// sendFollow queues a Follow for a Following, and records that it is in flight.  Every Follow this service
// sends goes through here, so an unfollow always knows whether one is still on its way.
func (service *Following) sendFollow(session data.Session, following *model.Following, actorURL string, objectID string) {

	const location = "service.Following.sendFollow"

	// Each send gets its own token.  The same Following can be sent more than once under the same activity id
	// (a resend, a resume), and only the report of the newest send may end the wait for it.
	token := primitive.NewObjectID().Hex()

	// RULE: Record it first, so the Undo can never see a Follow that was queued but not yet marked.  If the
	// record cannot be written the Follow still goes: a Following that is followed matters more than the ordering.
	// Its report then matches no record, and the Undo is not held for it.
	if err := service.deliveryStore().queued(session, following.UserID, following.FollowingID, token, time.Now()); err != nil {
		derp.Report(derp.Wrap(err, location, "Recording Follow as queued", following.FollowingID))
	}

	service.outboxService.SendFollow(session, actorURL, service.ActivityPubID(following), objectID, token)
}

// FollowDelivered records that the Follow named by followID, sent with this token, has finished: it was delivered,
// or its last retry failed.  Either way it cannot arrive later than the Undo.  An id that is not one of this
// server's Following Follows (a relay subscription's, a stranger's) is ignored, and so is a token that is not the
// newest one for its Following, or no token at all (a Follow queued before tokens existed).
func (service *Following) FollowDelivered(session data.Session, followID string, token string) error {

	userID, followingID, ok := service.ParseActivityPubID(followID)

	if !ok {
		return nil
	}

	if _, err := service.deliveryStore().finished(session, userID, followingID, token, time.Now()); err != nil {
		return derp.Wrap(err, "service.Following.FollowDelivered", "Recording Follow as delivered", followID)
	}

	return nil
}

// ParseActivityPubID is the reverse of ActivityPubID: it returns the User and Following that an id names.
// It accepts only an id this server's ActivityPubID could have made.
func (service *Following) ParseActivityPubID(id string) (userID primitive.ObjectID, followingID primitive.ObjectID, ok bool) {

	rest, found := strings.CutPrefix(id, service.host+"/@")

	if !found {
		return primitive.NilObjectID, primitive.NilObjectID, false
	}

	userHex, followingHex, found := strings.Cut(rest, "/pub/following/")

	if !found {
		return primitive.NilObjectID, primitive.NilObjectID, false
	}

	userID, userErr := primitive.ObjectIDFromHex(userHex)
	followingID, followingErr := primitive.ObjectIDFromHex(followingHex)

	if userErr != nil || followingErr != nil {
		return primitive.NilObjectID, primitive.NilObjectID, false
	}

	return userID, followingID, true
}

// followInFlight returns TRUE while the last Follow queued for a Following has not reported an outcome, and
// when (Unix seconds) the last one finished.  A Following with no record has nothing in flight, so its Undo goes
// out at once.  That is the case for a Follow queued before delivery was tracked, which is a one-time gap, and
// for one whose record could not be written.
func (service *Following) followInFlight(session data.Session, following *model.Following) (inFlight bool, settled int64, err error) {

	queuedAt, settledAt, err := service.deliveryStore().state(session, following.UserID, following.FollowingID)

	if err != nil {
		return false, 0, err
	}

	return queuedAt > settledAt, settledAt / 1000, nil
}

// undoSettleDelay returns how many more seconds an Undo must wait for the remote server to have processed a
// Follow that finished at settled (Unix seconds).  Zero settled means no Follow was ever recorded: nothing to wait for.
func undoSettleDelay(settled int64, now int64) int64 {

	if settled <= 0 {
		return 0
	}

	// A finish time in the future (clock skew between servers) waits the full settle time, never longer
	return min(max(settled+followUndoSettle-now, 0), followUndoSettle)
}

// disconnect_ActivityPub queues an ActivityPub "Undo" of the original "Follow" request, delivered
// post-commit to the followed actor per spec (https://www.w3.org/TR/activitypub/#undo-activity-outbox).
// It carries the Follow as payload (Outbox.SendUndoFollow), NOT a row reference, because the caller
// (Following.deleteNoStats) has already deleted the Following row. See POST-COMMIT-FEDERATION.md F4.
//
// The Undo must reach the remote server after the Follow, or the server keeps the Follow that arrives next.
// While a Follow is still on its way (queued, or being retried after a failed delivery) the Undo is held in a
// task of its own that checks back with backoff (RunUndoFollow).  Once the Follow has finished, the Undo goes
// out after a short settle.  A Following with no delivery record at all has nothing to wait for, and its Undo goes
// out at once (see followInFlight).
func (service *Following) disconnect_ActivityPub(session data.Session, following *model.Following) {

	const location = "service.Following.disconnect_ActivityPub"

	followMap := service.AsJSONLD(following)
	actorURL := service.ActivityPubActorID(following)

	inFlight, settled, err := service.followInFlight(session, following)

	// RULE: When the state cannot be read, hold the Undo as if the Follow were in flight.  That can only delay
	// it (up to followUndoMaxHold), never lose it or send it first.
	if err != nil {
		derp.Report(derp.Wrap(err, location, "Reading Follow delivery state", following.FollowingID))
		inFlight = true
	}

	now := time.Now().Unix()

	if inFlight {
		postcommit.Publish(session, service.queue, TaskUndoFollow, mapof.Any{
			"actor":       actorURL,
			"userId":      following.UserID.Hex(),
			"followingId": following.FollowingID.Hex(),
			"follow":      followMap,
			"since":       now,
		}, queue.WithDelaySeconds(int(followUndoMinRecheck/time.Second)))
		return
	}

	service.sendUndo(session, actorURL, followMap, undoSettleDelay(settled, now))
}

// sendUndo queues the Undo itself, after a delay in seconds
func (service *Following) sendUndo(session data.Session, actorURL string, followMap mapof.Any, delay int64) {

	var options []queue.TaskOption

	if delay > 0 {
		options = append(options, queue.WithDelaySeconds(int(delay)))
	}

	service.outboxService.SendUndoFollow(session, actorURL, followMap, options...)
}

// RunUndoFollow is one look of a held Undo at its Follow.  While the Follow is still in flight it asks to run
// again later, waiting longer each time.  Once the Follow has finished, or the Undo has been held for
// followUndoMaxHold, it queues the Undo, so an unfollow is never lost.
//
// RULE: A held Undo never returns queue.Error.  The queue gives up on an Error after eight tries, about four
// hours, and nothing then picks the task up again, so the unfollow would be lost before the ceiling.  Not being
// able to read the state is waited out the same way as a Follow in flight: Requeue starts a fresh copy with a
// fresh retry count, and the age of the Undo (since) is what ends the wait.
func (service *Following) RunUndoFollow(session data.Session, args mapof.Any) queue.Result {

	const location = "service.Following.RunUndoFollow"

	userID, userErr := primitive.ObjectIDFromHex(args.GetString("userId"))
	followingID, followingErr := primitive.ObjectIDFromHex(args.GetString("followingId"))
	follow := convert.MapOfAny(args["follow"])

	// A task with no Follow to undo can never succeed, so do not retry it
	if userErr != nil || followingErr != nil || len(follow) == 0 {
		return queue.Failure(derp.Internal(location, "Task is missing its user, following, or follow", args))
	}

	now := time.Now().Unix()
	since := args.GetInt64("since")

	// RULE: Look the Following up by both IDs, so a task can only ever read its own User's record
	queuedAt, settledAt, err := service.deliveryStore().state(session, userID, followingID)

	if err != nil {

		derp.Report(derp.Wrap(err, location, "Reading Follow delivery state", followingID))

		// Not out of time yet, so wait and look again
		if now-since < followUndoMaxHold {
			return queue.Requeue(undoRecheckDelay(now - since))
		}

		// Out of time, so go without knowing: better early than never
		queuedAt, settledAt = 0, 0
	}

	if (queuedAt > settledAt) && (now-since < followUndoMaxHold) {
		return queue.Requeue(undoRecheckDelay(now - since))
	}

	service.sendUndo(session, args.GetString("actor"), follow, undoSettleDelay(settledAt/1000, now))
	return queue.Success()
}

// undoRecheckDelay returns how long a held Undo sleeps before it looks at its Follow again, given how long it has
// been held already: half that long, between followUndoMinRecheck and followUndoMaxRecheck.
func undoRecheckDelay(heldSeconds int64) time.Duration {

	delay := time.Duration(max(heldSeconds, 0)) * time.Second / 2

	return min(max(delay, followUndoMinRecheck), followUndoMaxRecheck)
}
