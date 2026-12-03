package activitypub_user

import (
	"github.com/EmissarySocial/emissary/handler/activitypub"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
)

// init registers the handler for inbound Delete activities
func init() {
	inboxRouter.Add(vocab.ActivityTypeDelete, vocab.Any, func(context Context, activity streams.Document) error {

		const location = "handler.activitypub_user.inbox_DeleteAny"

		// RULE: No further processing required for non-public activities
		if activity.NotPublic() {
			return nil
		}

		// RULE: Actors can only delete objects from their own origin, not evict arbitrary cache entries (D19)
		if !activitypub.IsSameOrigin(activity.ActorID(), activity.Object().ID()) {
			return derp.Forbidden(location, "Actor and Object must share the same origin", activity.ActorID(), activity.Object().ID())
		}

		objectID := activity.Object().ID()

		// RULE: Read the cached copy BEFORE it is evicted below.  It is the only record of who
		// wrote the object that its own server vouched for, and nothing is fetched to learn it.
		cached := context.factory.ActivityStream().LoadCachedByURLs(context.session.Context(), []string{objectID})
		removeFromContexts := isDeletedByItsAuthor(cached, objectID, activity.ActorID())

		// Get an ActivityStream service for the User
		client := context.factory.ActivityStream().UserClient(context.user.UserID)

		// Force reload of the cache.  If the activity is still there, then it will be refreshed.
		// If the activity is gone, then it will be removed from the cache.
		_ = client.Delete(objectID)

		// RULE: A post its author deleted leaves every conversation context on this server.
		// Replies to it stay in their threads (FEP-f228 allows it).  The same-origin check above
		// is not enough on its own, because one origin hosts many accounts and the removal is
		// durable: it is bound to the author recorded in the cached copy.  An object that is not
		// cached cannot be attributed, so it stays listed, which fails closed.
		if removeFromContexts {
			if err := context.factory.Collection().RemoveFromAllContexts(context.session, objectID); err != nil {
				return derp.Wrap(err, location, "Removing deleted object from context collections", objectID)
			}
		}

		// Who let the dogs out?
		return nil
	})
}

// isDeletedByItsAuthor returns TRUE when the cached copy of a deleted object names the actor who
// signed the Delete as its author.  An object with no cached copy attributes nothing: FALSE.
func isDeletedByItsAuthor(cached map[string]streams.Document, objectID string, actorID string) bool {

	if (objectID == "") || (actorID == "") {
		return false
	}

	document, found := cached[objectID]

	if !found {
		return false
	}

	return document.AttributedTo().ID() == actorID
}
