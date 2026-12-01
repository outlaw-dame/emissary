package consumer

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ProcessInboxReaction finishes a Like, Dislike, or Announce that a User's inbox accepted: it fetches the
// reacted-to document, records the reaction in that document's response collection (a no-op unless it is a
// local Stream), and, when the reaction came from a followed actor, adds the document to the newsfeed.
// inbox_LikeOrAnnounce queues it post-commit, so the sender's request never waits on another server.
func ProcessInboxReaction(factory *service.Factory, session data.Session, user *model.User, args mapof.Any) queue.Result {

	const location = "consumer.ProcessInboxReaction"

	objectID := args.GetString("objectId")
	activityID := args.GetString("activityId")

	if (objectID == "") || (activityID == "") {
		return queue.Failure(derp.BadRequest(location, "objectId and activityId are required", activityID))
	}

	// Fetch through the User's own client, as a poll does, so the User's rules apply to the document
	document, err := factory.ActivityStream().UserClient(user.UserID).Load(objectID)

	if err != nil {

		// A host that is throttling us asks for a later try, not for this reaction to be dropped
		if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
			return queue.Requeue(delay)
		}

		// A document that is gone, or that the User's rules refuse, fails the same way every time.
		// It ends the task successfully, because a Failure would report the same known outcome on
		// every reaction to a deleted post.
		if derp.IsClientError(err) {
			log.Debug().Str("location", location).Str("object", objectID).Err(err).Msg("Dropping reaction to a document that cannot be loaded")
			return queue.Success()
		}

		return queue.Error(derp.Wrap(err, location, "Loading reacted-to document", objectID))
	}

	// Project the reaction into the reacted-to object's response collection.  This funnel is the SOLE
	// writer of response CollectionItems (D6); it is a no-op for remote and non-Stream objects.
	if err := factory.Stream().AddResponseCollectionItem(session, document.ID(), args.GetString("activityType"), activityID); err != nil {
		return queue.Error(derp.Wrap(err, location, "Projecting response into collection", activityID))
	}

	// Only a reaction from a followed, unmuted actor carries a followingId
	followingID, err := primitive.ObjectIDFromHex(args.GetString("followingId"))

	if (err != nil) || followingID.IsZero() {
		return queue.Success()
	}

	followingService := factory.Following()
	following := model.NewFollowing()

	if err := followingService.LoadByID(session, user.UserID, followingID, &following); err != nil {

		// The User stopped following in the meantime: nothing left to add to the newsfeed
		if derp.IsNotFound(err) {
			return queue.Success()
		}

		return queue.Error(derp.Wrap(err, location, "Loading Following", followingID))
	}

	if err := followingService.SaveNewsItem(session, &following, document, args.GetString("originType")); err != nil {
		return queue.Error(derp.Wrap(err, location, "Saving news item", user.UserID, activityID))
	}

	return queue.Success()
}
