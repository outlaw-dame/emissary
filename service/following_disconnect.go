package service

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Unfollow guarantees that the user is no longer following the specified URL.  If the user is already following this actor,
// then the Following record is disconnected. Otherwise, no action is taken.
func (service *Following) Unfollow(session data.Session, userID primitive.ObjectID, actorID string) error {

	const location = "service.Following.Unfollow"

	// If the actor ID is not a valid URL, it's probably a username/handle,
	// so try to resolve it into a URL using Sherlock/WebFinger.
	if uri.NotValidURL(actorID) {

		// Look up the Actor from the Activity service
		actor, err := service.activityService.GetActor(actorID)

		if err != nil {
			return derp.Wrap(err, location, "Finding Actor for URL", actorID)
		}

		actorID = actor.ID()
	}

	// Try to load the existing Following record for this user and URL
	following := model.NewFollowing()
	if err := service.LoadByURL(session, userID, actorID, &following); err != nil {

		if derp.IsNotFound(err) {
			return nil
		}

		return derp.Wrap(err, location, "Loading following for user and URL", userID, actorID)
	}

	// Disconnect the Following record
	return service.Delete(session, &following, "")
}

// Disconnect notifies the external service that a Following has ended (e.g. an ActivityPub
// Undo/Follow). It only ENQUEUES the notification (no blocking HTTP), so it is safe to call
// synchronously inside the deleting transaction; the actual send happens post-commit.
func (service *Following) Disconnect(session data.Session, following *model.Following) {

	switch {

	case following.Method == model.FollowingMethodActivityPub:
		service.disconnect_ActivityPub(session, following)

	case following.FollowState() == model.FollowStatePending && following.ProfileURL != "":
		// A request the remote actor has not answered yet.  Our Follow is already out (or queued),
		// so cancel it, otherwise the remote server keeps a request nobody can see or withdraw.
		service.disconnect_ActivityPub(session, following)
	}
}

// followUndoSettle is how many seconds a Follow gets to reach the remote server before an Undo for it
// may go out.  The two are separate queue tasks with no order between them, and a remote server that
// receives the Undo first has no Follow to cancel, so it keeps the Follow that arrives next.  Thirty
// seconds is long enough for the first delivery attempt, and short enough that nobody notices.
const followUndoSettle = int64(30)

// disconnect_ActivityPub queues an ActivityPub "Undo" of the original "Follow" request, delivered
// post-commit to the followed actor per spec (https://www.w3.org/TR/activitypub/#undo-activity-outbox).
// It carries the Follow as payload (Outbox.SendUndoFollow), NOT a row reference, because the caller
// (Following.deleteNoStats) has already deleted the Following row. See POST-COMMIT-FEDERATION.md F4.
//
// A follow that was only just created still has its Follow in the queue, so the Undo waits out the
// rest of followUndoSettle.  A Follow that fails its first delivery and is retried later can still
// land after the Undo; closing that gap would take a check inside the sender, which has no idea what a
// Following is.
func (service *Following) disconnect_ActivityPub(session data.Session, following *model.Following) {
	followMap := service.AsJSONLD(following)
	actorURL := service.ActivityPubActorID(following)

	var options []queue.TaskOption

	if wait := undoDelay(following, time.Now().Unix()); wait > 0 {
		options = append(options, queue.WithDelaySeconds(int(wait)))
	}

	service.outboxService.SendUndoFollow(session, actorURL, followMap, options...)
}

// undoDelay returns how many more seconds an Undo should wait, given how long ago the Follow it
// cancels was created.  A creation date in the future (clock skew between servers) counts as brand
// new, so the wait never exceeds followUndoSettle.
func undoDelay(following *model.Following, now int64) int64 {

	age := max(now-following.CreateDate/1000, 0)

	return max(followUndoSettle-age, 0)
}
