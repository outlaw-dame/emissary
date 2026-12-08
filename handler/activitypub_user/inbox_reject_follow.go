package activitypub_user

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
)

// init registers the handler for inbound Reject/Follow activities
func init() {
	inboxRouter.Add(vocab.ActivityTypeReject, vocab.ActivityTypeFollow, inbox_RejectFollow)
}

// inbox_RejectFollow handles a remote server declining our follow request.  Without it, a declined
// request looked like one whose Accept was lost, and ResendUnacceptedFollow sent it again.
func inbox_RejectFollow(context Context, activity streams.Document) error {

	const location = "handler.activitypub_user.inbox_RejectFollow"

	followingService := context.factory.Following()

	// The object is our original Follow.  Passing our hostname binds it to THIS domain, as for an Accept.
	userID, followingID, err := service.ParseProfileURL_AsFollowing(context.factory.Hostname(), activity.Object().ID())

	if err != nil {
		return derp.Wrap(err, location, "Parsing followingID", activity.Object().ID())
	}

	following := model.NewFollowing()
	if err := followingService.LoadByID(context.session, userID, followingID, &following); err != nil {

		// The user already unfollowed, so there is nothing left to update
		if derp.IsNotFound(err) {
			return nil
		}

		return derp.Wrap(err, location, "Loading `Following` record", userID, followingID)
	}

	// RULE: Only the actor we asked may decline
	if following.ProfileURL != activity.ActorID() {
		return derp.Forbidden(location, "Invalid `Reject` transaction", following.ProfileURL, activity.ActorID())
	}

	if err := followingService.SetStatusRejected(context.session, &following); err != nil {
		return derp.Wrap(err, location, "Saving rejected `Following`", following.FollowingID)
	}

	return nil
}
