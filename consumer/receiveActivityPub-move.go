package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
)

// ReceiveActivityPubMove processes an incoming ActivityPub Move activity
// This only works for an `Actor` who is moving themselves to a new URL
func ReceiveActivityPubMove(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.ReceiveActivityPubMove"

	// Collect arguments
	actorURL := args.GetString("actor")
	objectURL := args.GetString("object") // nolint:scopeguard
	targetURL := args.GetString("target")

	// RULE: The Actor and Object must be the same URL
	if actorURL != objectURL {
		return queue.Failure(derp.BadRequest(location, "Actors can only `Move` themselves.", "actor: "+actorURL, "object: "+objectURL))
	}

	// Load and validate the Target actor
	client := factory.ActivityStream().AppClient()
	target, err := client.Load(targetURL, ascache.WithWriteOnly())

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Loading Target document", "target: "+targetURL))
	}

	if err := acceptMoveTarget(session, factory.Recommendation(), target, actorURL, targetURL); err != nil {
		return queue.Failure(err)
	}

	// Try to update all "Following" records that point to the old Actor URL
	followingService := factory.Following()
	ruleService := factory.Rule()

	followings, err := followingService.RangeByActorID(session, actorURL)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Loading Following records", "actor: "+actorURL))
	}

	for following := range followings {
		if err := migrateOrBlockFollowing(session, ruleService, followingService, following, actorURL, targetURL); err != nil {
			return queue.Error(derp.Wrap(err, location, "Migrating Following record", "followingID", following.FollowingID))
		}
	}

	// Try to remove the original Actor from the cache
	if err := factory.ActivityStream().Delete(actorURL); err != nil {
		if !derp.IsNotFound(err) {
			return queue.Error(derp.Wrap(err, location, "Removing Actor from cache", "actor: "+actorURL))
		}
	}

	// Ohio.
	return queue.Success()
}

// moveQueuer queues the replacement of an account that moved on the lists that name it (service.Recommendation)
type moveQueuer interface {
	QueueFollowMove(session data.Session, oldActorID string)
}

// acceptMoveTarget checks the destination a Move activity names and, when it agrees, queues the swap on
// Recommends lists.  Only the old actor is queued: the task reads both accounts again itself, so nothing in the
// activity is trusted past this point.
func acceptMoveTarget(session data.Session, lists moveQueuer, target streams.Document, actorURL string, targetURL string) error {

	const location = "consumer.acceptMoveTarget"

	// RULE: The target document must be an Actor
	if !target.IsActor() {
		return derp.BadRequest(location, "Target document must be an Actor", "target", target.Value())
	}

	// RULE: The document must be the one the Move named, and the destination must be a different account.  The
	// activity's target is what Followings are pointed at, so a document that answers under another id (or a
	// Move to oneself) cannot stand in for it.
	if (target.ID() != targetURL) || (targetURL == actorURL) {
		return derp.BadRequest(location, "Target document is not a different account at the address named", "actor: "+actorURL, "target: "+targetURL)
	}

	// RULE: the target must back-reference the moving actor via `alsoKnownAs`. Without this, ANY actor
	// could redirect all of another actor's local followers to an arbitrary destination -- a
	// follower-hijack primitive. The Move only proceeds if the target claims the origin as an alias.
	if !service.TargetClaimsActor(target, actorURL) {
		return derp.Forbidden(location, "Target actor does not claim the moving actor in alsoKnownAs", "actor: "+actorURL, "target: "+targetURL)
	}

	lists.QueueFollowMove(session, actorURL)
	return nil
}

// migrateOrBlockFollowing moves a single Following record to the Move target, UNLESS the following's
// User blocks the origin actor -- in which case it copies the block to the target instead of following
// the actor to its new home (R20).
func migrateOrBlockFollowing(session data.Session, ruleService *service.Rule, followingService *service.Following, following model.Following, actorURL string, targetURL string) error {

	const location = "consumer.migrateOrBlockFollowing"

	disposition, err := ruleService.DispositionForKeys(session, following.UserID, model.ActorMatchKeys(actorURL), time.Now().Unix())

	if err != nil {
		return derp.Wrap(err, location, "Checking block rules", "userID", following.UserID)
	}

	if disposition.IsBlocked() {
		return ruleService.BlockActor(session, following.UserID, targetURL, "Blocked actor moved to this account")
	}

	return followingService.Move(session, &following, targetURL)
}
