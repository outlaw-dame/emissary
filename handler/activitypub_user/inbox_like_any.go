package activitypub_user

import (
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/handler/activitypub"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/rs/zerolog/log"
)

// init registers the handler for inbound Like activities
func init() {
	inboxRouter.Add(vocab.ActivityTypeLike, vocab.Any, inbox_LikeOrAnnounce)
}

// inbox_LikeOrAnnounce handles all Like/Dislike/Announce activities delivered to a User's inbox.
func inbox_LikeOrAnnounce(context Context, activity streams.Document) error {

	const location = "handler.activitypub_user.inbox_LikeOrAnnounce"

	// RULE: If the Activity does not have an ID, then make a new "fake" one.
	if activity.ID() == "" {
		activity.SetProperty(vocab.PropertyID, activitypub.FakeActivityID(activity))
	}

	// Collect the ActorID for this Activity
	actorID := activity.ActorID()

	if actorID == "" {
		return derp.BadRequest(location, "Activity must have an ActorID", activity.Value())
	}

	// ACCEPTANCE: A User's inbox is a curated newsfeed, so it does not accept arbitrary traffic.
	// Accept only when the activity is a private message to us, a self-message, or comes from an
	// actor we Follow (see COLLECTIONS-REDESIGN.md D8). `following` is nil for the first two cases.
	following, accepted := isMessageAllowed(context, activity, actorID)

	// RULE: An FEP-dd4b quote of one of this server's posts is accepted from anyone, because its consent is
	// decided by the quoted post's policy (QuoteAuthorization.ReceiveQuoteAnnounce), not by who the User
	// follows.  Only the object's id is read here; the task loads it.
	isQuote := service.IsQuoteAnnounce(activity)

	if !accepted && isQuote && isLocalObject(context, activity.Object().ID()) {
		accepted = true
	}

	if !accepted {
		// SILENT DROP: return success (not an error — a 5xx makes the sender retry a delivery we
		// will never accept), plus a console line for dev visibility (resolved Q2).
		log.Debug().Str("location", location).Str("actor", actorID).Str("activity", activity.ID()).Msg("Dropping inbox activity from a non-followed, non-self actor")
		return nil
	}

	// RULE: Evaluate the sender against this User's rules (R9). Self-messages are exempt -- a local
	// user's own reactions loop back through this same funnel and must never be filtered. A remote
	// blocked sender is already rejected at the Stage-2 inbox gate; the BLOCK branch here is the
	// authoritative gate for the self-loopback path and defense-in-depth for the rest.
	var disposition model.RuleDisposition

	if actorID != context.user.ActivityPubURL() {
		d, err := context.factory.Rule().ActorDisposition(context.session, context.user.UserID, activity, time.Now().Unix())

		if err != nil {
			return derp.Wrap(err, location, "Checking rules", actorID)
		}

		disposition = d
	}

	// BLOCK drops the reaction entirely: no fetch (possibly from a blocked server), no cache write,
	// no response-collection entry, no newsfeed item.
	if disposition.IsBlocked() {
		return nil
	}

	// Add the activity into the ActivityStream cache (for statistics)
	if err := context.factory.ActivityStream().Save(activity); err != nil {
		return derp.Wrap(err, location, "Saving activity", activity.ID())
	}

	// RULE: A reaction must name its object.  One embedded without an id cannot be fetched or recorded,
	// so it is dropped here rather than queued as a task that would fail on every delivery.
	if activity.Object().ID() == "" {
		log.Debug().Str("location", location).Str("activity", activity.ID()).Msg("Dropping reaction whose object has no id")
		return nil
	}

	// RULE: The reacted-to document is fetched by a post-commit task, never during this request.  The
	// fetch reaches another server, and a sender such as a relay hangs up after a few seconds: a slow
	// fetch used to roll this transaction back and lose the delivery, and every failure made the relay
	// back off from this host.  The task retries a failed fetch instead.
	args := reactionTaskArgs(context.factory.Hostname(), context.user.UserID.Hex(), activity, following, disposition.IsMuted())

	if isQuote {
		args["quote"] = true
		args["actorId"] = actorID // The signed sender, which the task binds the fetched Announce to
	}
	postcommit.Publish(context.session, context.factory.Queue(), "ProcessInboxReaction", args)

	// Success.
	return nil
}

// reactionTaskArgs builds the ProcessInboxReaction arguments.  Only a reaction from an actor we Follow
// (`following` is non-nil) that is not muted carries a followingId, which is what puts the reacted-to post in
// the newsfeed.  A muted actor's reactions stay in the collection totals (R9) but never surface in the feed.
func reactionTaskArgs(hostname string, userID string, activity streams.Document, following *model.Following, muted bool) mapof.Any {

	args := mapof.Any{
		"hostname":     hostname,
		"userId":       userID,
		"activityId":   activity.ID(),
		"activityType": activity.Type(),
		"objectId":     activity.Object().ID(),
		"originType":   getOriginType(activity.Type()),
	}

	if (following != nil) && !muted {
		args["followingId"] = following.FollowingID.Hex()
	}

	return args
}

// isLocalObject returns TRUE when an object id names something on this server (by origin alone; nothing is
// loaded)
func isLocalObject(context Context, objectID string) bool {

	host := context.factory.Host()

	if (objectID == "") || (host == "") {
		return false
	}

	return strings.HasPrefix(objectID, host+"/")
}

// isMessageAllowed decides whether an inbound activity is allowed into this User's inbox, per D8.
// It returns the matching Following record (non-nil ONLY when acceptance was granted BY a Following
// relationship — used to drive the newsfeed side-effect) and a boolean acceptance verdict.
func isMessageAllowed(context Context, activity streams.Document, actorID string) (*model.Following, bool) {

	const location = "handler.activitypub_user.isMessageAllowed"

	// RULE: Allow messages if the Sender and Receiver are identical (self-message).
	if actorID == context.user.ActivityPubURL() {
		return nil, true
	}

	// RULE: Allow Private message addressed specifically to this user.
	if activity.NotPublic() {
		return nil, true
	}

	// RULE: Allow if the sender is in our Following collection.
	followingService := context.factory.Following()
	following := model.NewFollowing()

	if err := followingService.LoadByURL(context.session, context.user.UserID, actorID, &following); err == nil {
		return &following, true

	} else if !derp.IsNotFound(err) {
		// A real load error (not merely "no record") — report but do not accept.
		derp.Report(derp.Wrap(err, location, "Querying Following record", actorID))
	}

	// Otherwise: not accepted.
	return nil, false
}
