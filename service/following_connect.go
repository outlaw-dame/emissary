package service

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/asrules"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Follow guarantees that the user is following the specified URL.  If the user is already following this actor,
// then the Following record is returned. If not, a new Following record is created.
func (service *Following) Follow(session data.Session, userID primitive.ObjectID, actorID string) (model.Following, error) {

	const location = "service.Following.Follow"

	// If the actor ID is not a valid URL, it's probably a username/handle,
	// so try to resolve it into a URL using Sherlock/WebFinger.
	if uri.NotValidURL(actorID) {

		// Look up the Actor from the Activity service
		actor, err := service.activityService.GetActor(actorID)

		if err != nil {
			return model.NewFollowing(), derp.Wrap(err, location, "Finding Actor for URL", actorID)
		}

		actorID = actor.ID()
	}

	// Try to load the existing Following record for this user and URL
	following := model.NewFollowing()
	err := service.LoadByURL(session, userID, actorID, &following)

	if err == nil {

		if err := service.FollowExisting(session, &following); err != nil {
			return model.NewFollowing(), derp.Wrap(err, location, "Following existing Following", following.FollowingID)
		}

		return following, nil
	}

	if !derp.IsNotFound(err) {
		return model.NewFollowing(), derp.Wrap(err, location, "Loading following for user and URL", userID, actorID)
	}

	// If the record is not found, then create a new one
	following.UserID = userID
	following.URL = actorID

	if err := service.Connect(session, &following); err != nil {
		return model.NewFollowing(), derp.Wrap(err, location, "Connecting to ActivityPub actor", following)
	}

	// Success!
	return following, nil
}

// FollowExisting handles an explicit follow of an actor that already has a Following record. A
// pending or accepted follow is left alone, so repeating the request is harmless. A blocked one
// resumes, a declined one starts over, and one that never connected is tried again.
func (service *Following) FollowExisting(session data.Session, following *model.Following) error {

	const location = "service.Following.FollowExisting"

	// RULE: a Following blocked by a (since-deleted) rule resumes only on an explicit
	// re-follow like this one, never automatically (R8)
	if following.Status == model.FollowingStatusBlocked {
		if err := service.Resume(session, following); err != nil {
			return derp.Wrap(err, location, "Resuming blocked Following", following.FollowingID)
		}
	}

	// RULE: a declined request starts over on an explicit re-follow, like Mastodon
	if err := service.Refollow(session, following); err != nil {
		return derp.Wrap(err, location, "Re-following declined Following", following.FollowingID)
	}

	// RULE: a Following that never reached the remote actor (no method yet, and the connection
	// failed or the actor is gone or paused) gets another attempt.
	if following.Method == "" && following.FollowState() == model.FollowStateNone {
		switch following.Status {
		case model.FollowingStatusFailure, model.FollowingStatusGone, model.FollowingStatusPaused:
			following.StatusMessage = ""
			following.ErrorCount = 0

			if err := service.Connect(session, following); err != nil {
				return derp.Wrap(err, location, "Reconnecting Following", following.FollowingID)
			}
		}
	}

	return nil
}

// Refollow sends a new Follow request for a Following that the remote actor declined.  Any other
// Following is left alone, so a repeated follow of a pending or accepted account changes nothing.
func (service *Following) Refollow(session data.Session, following *model.Following) error {

	if !following.Declined {
		return nil
	}

	following.Declined = false
	following.Method = ""
	following.StatusMessage = ""
	following.ErrorCount = 0

	return service.Connect(session, following)
}

// Connect attempts to connect to a new URL and determines how to follow it.
func (service *Following) Connect(session data.Session, following *model.Following) error {

	const location = "service.Following.Connect"

	// RULE: If we're already following via ActivityPub, then do not reconnect
	if following.Method == model.FollowingMethodActivityPub {
		return nil
	}

	// RULE: R11 -- a Following cannot be created while a block still covers this actor. This mirrors
	// the identical check in Resume, and it is what MAKES the reveal below safe: the refusal is now an
	// explicit, friendly decision about BLOCK alone, instead of an opaque 403 from the rules client
	// that also swept up mutes and labels.
	disposition, err := service.ruleService.DispositionForKeys(session, following.UserID, model.ActorMatchKeys(following.URL), time.Now().Unix())

	if err != nil {
		return derp.Wrap(err, location, "Checking rules before connecting", following.URL)
	}

	if disposition.IsBlocked() {
		return derp.Validation("You have blocked this account. Remove the block rule before following it.")
	}

	// Try to load the Actor in the cache.
	//
	// RULE: an explicit follow is a deliberate request FOR this actor, not unsolicited content, so the
	// viewer's own rules must not refuse the fetch. R19 exists to keep hidden content from being pulled
	// in behind the User's back; it should never stop the User from acting on their own intent. Without
	// the reveal, merely MUTING an account made it impossible to follow -- and the failure surfaced as
	// a raw 403 that took down the whole enclosing form. BLOCK is still refused, above.
	client := service.activityService.UserClient(following.UserID)
	actor, err := client.Load(following.URL, asrules.WithReveal(true))

	if err != nil {
		if inner := service.SetStatusFailure(session, following, followingStatusMessage(err)); inner != nil {
			return derp.Wrap(inner, location, "Refreshing ActivityPub Actor; Unable to mark `Following` record as `Failure`", err)
		}
		return derp.Wrap(err, location, "Refreshing ActivityPub Actor")
	}

	// Set values in the Following record...
	following.Label = actor.Name()
	following.ProfileURL = actor.ID()
	following.IconURL = actor.IconOrImage().URL()
	following.Username = actor.UsernameOrID()

	// Record what kind of account this is, which decides its Newsfeed segment
	if err := service.RefreshAccountType(session, following, actor); err != nil {
		return derp.Wrap(err, location, "Recording account type", following.FollowingID)
	}

	// Persist, folding onto any existing follow of this actor so a duplicate (double-click,
	// concurrent request, or a create that raced another) updates the original row instead of
	// inserting a second one. profileUrl is resolved above, so reconciliation is now meaningful;
	// idx_Following_User_Profile_Unique is the backstop that turns a lost race into a retry.
	if err := service.reconcileAndSave(session, following, func() error {
		return service.SetStatusLoading(session, following)
	}); err != nil {
		return derp.Wrap(err, location, "Setting `Following` status to `Loading`", following)
	}

	// Prep arguments to send to queue consumers
	queueArgs := mapof.Any{
		"hostname":    service.hostname,
		"userId":      following.UserID.Hex(),
		"followingId": following.FollowingID.Hex(),
	}

	// Try to connect to push services (now, only ActivityPub).  Published post-commit:
	// the task references this Following record, so it must not run until the enclosing
	// transaction has committed (otherwise the worker's session cannot see the row).
	postcommit.Publish(session, service.queue, "ConnectPushService", queueArgs)

	// Kool-Aid man says "ooooohhh yeah!"
	return nil
}

// ConnectActivityPub attempts to connect to a remote user using ActivityPub.
func (service *Following) ConnectActivityPub(session data.Session, following *model.Following, remoteActor *streams.Document) error {

	const location = "service.Following.ConnectActivityPub"

	// Update the Following record with the remote URL
	following.ProfileURL = remoteActor.ID()
	following.StatusMessage = "Pending ActivityPub connection"

	// Try to get the Actor (don't need Following channel)
	localActor, err := service.userService.ActivityPubActor(session, following.UserID)

	if err != nil {
		return derp.Wrap(err, location, "Getting ActivityPub actor", following.UserID)
	}

	// Send the ActivityPub Follow request as a post-commit queue task (F3): the signed HTTP
	// delivery happens after this transaction commits and is independently retryable. The signing
	// key is resolved in the sender consumer via SendLocator.Actor(localActor.ActorID()).
	followingURL := service.ActivityPubID(following)
	log.Debug().Str("loc", location).Msg("Sending ActivityPub Follow request to: " + remoteActor.ID())
	service.outboxService.SendFollow(session, localActor.ActorID(), followingURL, remoteActor.ID())

	// Success!
	return nil
}

// followAcceptGrace is how long, in seconds, a Follow may wait for its Accept before a poll sends
// it again. It only has to outlast the first poll, which runs moments after Connect.
const followAcceptGrace = int64(60 * 60)

// followResendWindow is how long, in seconds after the Following was created, a poll may send its
// unaccepted Follow again.  With the default daily poll, that is about a week of re-sends at most.
const followResendWindow = int64(7 * 24 * 60 * 60)

// AwaitingAccept returns TRUE when a Following targets an ActivityPub actor that has never accepted
// our Follow, and the Follow was sent long enough ago that its Accept should have arrived.
func (service *Following) AwaitingAccept(following *model.Following, remoteActor *streams.Document, now int64) bool {

	// RULE: Only a Following whose method is still undecided is waiting.  An Accept sets the ActivityPub
	// method (inbox_AcceptFollow), and a Reject, or an actor with no inbox, sets the Poll method
	// (inbox_RejectFollow, ConnectPushService).  So a declined request is never sent again.
	if following.Method != "" {
		return false
	}

	// RULE: Re-send only while the follow is new.  A lost Accept is a problem of the first days, and a
	// server that never answers must not receive a signed Follow from us on every poll forever.  An older
	// follow is restarted by following again.
	if (now - following.CreateDate/1000) > followResendWindow {
		return false
	}

	// RULE: Only an actor with an inbox can accept a Follow.  RSS and other polled sources never will.
	if remoteActor.Inbox().IsNil() {
		return false
	}

	// RULE: Mirror ConnectPushService.  Local servers follow only local actors, and public servers
	// only public ones, so a Follow that Connect would not send is not sent here either.
	if uri.IsLocalHostname(service.host) != uri.IsLocalHostname(following.ProfileURL) {
		return false
	}

	// RULE: Connect stamps LastPolled when it sends the first Follow, and the first poll runs moments
	// later, before any Accept could arrive.  Only a later poll may decide the Accept was lost.
	return (now - following.LastPolled) >= followAcceptGrace
}

// ResendUnacceptedFollow sends the ActivityPub Follow again when the remote actor never accepted it.
// It returns TRUE when a Follow was sent.
func (service *Following) ResendUnacceptedFollow(session data.Session, following *model.Following, remoteActor *streams.Document, now int64) bool {

	// A remote server keeps a follower only once our inbox has taken its Accept, and some send that
	// Accept exactly once.  A relay such as buzzrelay drops the follower whenever that single delivery
	// fails or times out, and the follow then looks successful here while nothing ever arrives.  A
	// Follow for an actor that is already followed is harmless, because ActivityPub servers answer it
	// with another Accept, so a lost Accept is repaired on the next poll.
	if !service.AwaitingAccept(following, remoteActor, now) {
		return false
	}

	// The same Follow that ConnectActivityPub sent: same id, so the Accept still names this record,
	// sent as the same actor, and delivered post-commit (F3) so a rolled-back poll sends nothing.
	log.Debug().Str("loc", "service.Following.ResendUnacceptedFollow").Msg("Re-sending unaccepted ActivityPub Follow to: " + remoteActor.ID())
	service.outboxService.SendFollow(session, service.ActivityPubActorID(following), service.ActivityPubID(following), remoteActor.ID())

	return true
}

// Resume re-activates a BLOCKED Following on the user's explicit re-follow (R8): ActivityPub rows and
// rows still waiting on an answer re-send their Follow request (an Undo/Follow went out when the row
// was blocked), poll rows simply resume polling. Never called by the restore pass -- re-following is a user decision.
func (service *Following) Resume(session data.Session, following *model.Following) error {

	const location = "service.Following.Resume"

	// RULE: only BLOCKED rows can be resumed
	if following.Status != model.FollowingStatusBlocked {
		return nil
	}

	// RULE: R11 -- a Following cannot resume while a block still covers this actor
	keys := append(model.ActorMatchKeys(following.URL), model.ActorMatchKeys(following.ProfileURL)...)
	disposition, err := service.ruleService.DispositionForKeys(session, following.UserID, keys, time.Now().Unix())

	if err != nil {
		return derp.Wrap(err, location, "Checking rules before resuming", following.URL)
	}

	if disposition.IsBlocked() {
		return derp.Validation("You have blocked this account. Remove the block rule before following it.")
	}

	service.resendFollowOnResume(session, following)

	// Back to LOADING: the Accept handler (or the next poll) promotes it to SUCCESS from here
	return service.SetStatusLoading(session, following)
}

// resendFollowOnResume sends the Follow again for a row that is being resumed.  Two kinds of row had a
// Follow out when they were blocked, and an Undo went after it: an accepted one (method ACTIVITYPUB)
// and one still waiting for an answer (no method yet, but a resolved actor).  Both need a fresh Follow
// now, with the same id so a later Accept still names this record.  Rows polled over RSS or similar
// have nobody to ask.
func (service *Following) resendFollowOnResume(session data.Session, following *model.Following) {

	accepted := following.Method == model.FollowingMethodActivityPub
	pending := following.Method == "" && following.ProfileURL != ""

	if !accepted && !pending {
		return
	}

	service.outboxService.SendFollow(session, service.ActivityPubActorID(following), service.ActivityPubID(following), service.followObject(following))
}
