package consumer

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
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

	// Arguments are checked before the factory is touched, so a malformed task fails without it
	if (args.GetString("objectId") == "") || (args.GetString("activityId") == "") {
		return queue.Failure(derp.BadRequest("consumer.ProcessInboxReaction", "objectId and activityId are required", args.GetString("activityId")))
	}

	return processInboxReaction(reactionFactory{factory: factory, session: session}, user, args)
}

// reactionDeps is what ProcessInboxReaction needs from the services, so a test can drive every branch
type reactionDeps interface {
	LoadDocument(userID primitive.ObjectID, url string) (streams.Document, error)
	AddResponseCollectionItem(objectID string, activityType string, activityID string) error
	LoadFollowing(userID primitive.ObjectID, followingID primitive.ObjectID, following *model.Following) error
	SaveNewsItem(following *model.Following, document streams.Document, originType string) error
	ReceiveQuoteAnnounce(user *model.User, signedActorID string, announce streams.Document, quoted streams.Document) (bool, error)
}

// processInboxReaction is ProcessInboxReaction's body
func processInboxReaction(deps reactionDeps, user *model.User, args mapof.Any) queue.Result {

	const location = "consumer.ProcessInboxReaction"

	objectID := args.GetString("objectId")
	activityID := args.GetString("activityId")

	if (objectID == "") || (activityID == "") {
		return queue.Failure(derp.BadRequest(location, "objectId and activityId are required", activityID))
	}

	// Fetch through the User's own client, as a poll does, so the User's rules apply to the document
	document, err := deps.LoadDocument(user.UserID, objectID)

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

	// An FEP-dd4b quote (an Announce with commentary) is the Announce itself: its own post in the newsfeed,
	// quoting the object.  The Announce was cached by the inbox, so loading it is a database read.
	newsDocument := document
	originType := args.GetString("originType")
	recorded := false

	if args.GetBool("quote") {

		announce, err := deps.LoadDocument(user.UserID, activityID)

		if err != nil {

			if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
				return queue.Requeue(delay)
			}

			if !derp.IsClientError(err) {
				return queue.Error(derp.Wrap(err, location, "Loading quote Announce", activityID))
			}

			log.Debug().Str("location", location).Str("activity", activityID).Err(err).Msg("Reading a quote Announce as a boost, because it cannot be loaded")

		} else {

			// A quote of this User's own post is recorded in its shares only when its policy approves it
			recorded, err = deps.ReceiveQuoteAnnounce(user, args.GetString("actorId"), announce, document)

			if err != nil {
				return queue.Error(derp.Wrap(err, location, "Deciding quote of a local post", activityID))
			}

			newsDocument = announce
			originType = model.OriginTypePrimary
		}
	}

	// Project the reaction into the reacted-to object's response collection.  This funnel is the SOLE
	// writer of response CollectionItems (D6); it is a no-op for remote and non-Stream objects.  A quote of a
	// local post was recorded (or refused) above, by its policy.
	if !recorded {
		if err := deps.AddResponseCollectionItem(document.ID(), args.GetString("activityType"), activityID); err != nil {
			return queue.Error(derp.Wrap(err, location, "Projecting response into collection", activityID))
		}
	}

	// Only a reaction from a followed, unmuted actor carries a followingId
	followingID, err := primitive.ObjectIDFromHex(args.GetString("followingId"))

	if (err != nil) || followingID.IsZero() {
		return queue.Success()
	}

	following := model.NewFollowing()

	if err := deps.LoadFollowing(user.UserID, followingID, &following); err != nil {

		// The User stopped following in the meantime: nothing left to add to the newsfeed
		if derp.IsNotFound(err) {
			return queue.Success()
		}

		return queue.Error(derp.Wrap(err, location, "Loading Following", followingID))
	}

	if err := deps.SaveNewsItem(&following, newsDocument, originType); err != nil {
		return queue.Error(derp.Wrap(err, location, "Saving news item", user.UserID, activityID))
	}

	return queue.Success()
}

// reactionFactory is reactionDeps on the real services, inside the task's session
type reactionFactory struct {
	factory *service.Factory
	session data.Session
}

func (deps reactionFactory) LoadDocument(userID primitive.ObjectID, url string) (streams.Document, error) {
	return deps.factory.ActivityStream().UserClient(userID).Load(url)
}

func (deps reactionFactory) AddResponseCollectionItem(objectID string, activityType string, activityID string) error {
	return deps.factory.Stream().AddResponseCollectionItem(deps.session, objectID, activityType, activityID)
}

func (deps reactionFactory) LoadFollowing(userID primitive.ObjectID, followingID primitive.ObjectID, following *model.Following) error {
	return deps.factory.Following().LoadByID(deps.session, userID, followingID, following)
}

func (deps reactionFactory) ReceiveQuoteAnnounce(user *model.User, signedActorID string, announce streams.Document, quoted streams.Document) (bool, error) {
	return deps.factory.QuoteAuthorization().ReceiveQuoteAnnounce(deps.session, user, signedActorID, announce, quoted)
}

func (deps reactionFactory) SaveNewsItem(following *model.Following, document streams.Document, originType string) error {
	return deps.factory.Following().SaveNewsItem(deps.session, following, document, originType)
}
