package activitypub_user

import (
	"strings"

	"github.com/EmissarySocial/emissary/handler/activitypub"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
)

// init registers the handler for inbound Delete activities
func init() {
	inboxRouter.Add(vocab.ActivityTypeDelete, vocab.Any, func(context Context, activity streams.Document) error {

		const location = "handler.activitypub_user.inbox_DeleteAny"

		// RULE: A Delete of a FEP-044f QuoteAuthorization revokes it, public or not: every quote in this User's
		// newsfeed that relies on it is no longer approved.  Nothing is fetched.  See deletedQuoteStamp for
		// which Deletes count.
		stamp, embedded, err := deletedQuoteStamp(activity)

		if err != nil {
			return derp.Wrap(err, location, "Reading Delete of a QuoteAuthorization")
		}

		if stamp != "" {

			if err := context.factory.NewsFeed().RevokeQuoteAuthorization(context.session, context.user.UserID, stamp); err != nil {
				return derp.Wrap(err, location, "Revoking quotes", stamp)
			}

			// An embedded stamp is all there is to this Delete.  One named by its URL alone goes on as usual.
			if embedded {
				_ = context.factory.ActivityStream().UserClient(context.user.UserID).Delete(stamp)
				return nil
			}
		}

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

// deletedQuoteStamp returns the FEP-044f stamp a Delete revokes, and whether the Delete embeds it (the stamp is
// then the whole object) or names it by URL alone.  A stamp counts only when it belongs to the actor who sent
// the Delete (isStampOf), because one origin hosts many accounts and an origin match alone would let any of
// them revoke another's stamps.  An embedded stamp of another actor is Forbidden; a URL that is not the actor's
// is not a stamp as far as this Delete goes (it may be any other object), so it returns nothing.
func deletedQuoteStamp(activity streams.Document) (string, bool, error) {

	const location = "handler.activitypub_user.deletedQuoteStamp"

	object := activity.Get(vocab.PropertyObject)

	if !object.IsString() && service.IsQuoteAuthorizationType(object.Type()) {

		if !isStampOf(activity.ActorID(), object.ID(), object.AttributedTo().ID()) {
			return "", true, derp.Forbidden(location, "A QuoteAuthorization can only be deleted by the actor it belongs to", activity.ActorID(), object.ID())
		}

		return object.ID(), true, nil
	}

	if object.IsString() && isStampOf(activity.ActorID(), object.ID(), "") {
		return object.ID(), false, nil
	}

	return "", false, nil
}

// isStampOf returns TRUE when a stamp belongs to an actor: its URL sits under the actor's URL (which also puts
// it on the actor's origin), and when it names an author (`attributedTo`), that is the actor.  The URL is what
// ties it to the account, because an account can write any `attributedTo` it likes into a document of its own.
func isStampOf(actorID string, stampID string, attributedTo string) bool {

	if (actorID == "") || (stampID == "") {
		return false
	}

	if (attributedTo != "") && (attributedTo != actorID) {
		return false
	}

	return strings.HasPrefix(stampID, strings.TrimSuffix(actorID, "/")+"/")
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
