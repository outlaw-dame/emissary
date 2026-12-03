package consumer

import (
	"strconv"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AddToCollection adds a message to a collection / reply chain managed by this server.
func AddToCollection(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.AddToCollection"

	// Parse the UserID
	userID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Parsing userID", args))
	}

	// Parse the target URL to MAYBE add to a collection
	objectID := args.GetString("url")

	// Load/cache the document being added to the collection
	activityService := factory.ActivityStream()
	client := activityService.UserClient(userID)
	document, err := client.Load(objectID)

	if err != nil {
		return requeue(derp.Wrap(err, location, "Loading document", "url: "+objectID))
	}

	// Record this reply in the LOCAL parent's Replies collection, if the parent
	// is a Stream we own. This is independent of context ownership: we track
	// replies to our own Streams even when the thread's context is remote.
	// A reply the parent's policy refuses never gets here: the inbox drops it (RefusesReply).
	if err := factory.Stream().AddReply(session, document.InReplyTo().String(), document.ID()); err != nil {
		return requeue(derp.Wrap(err, location, "Adding reply to parent collection", "url: "+objectID))
	}

	// Try to use the document's `context` to add it to a Collection.
	if result := addToCollection_Context(factory, session, args, document); result.NotNil() {
		return result
	}

	// Try to use the document's `inReplyTo` to add it to a Collection.
	if result := addToCollection_InReplyTo(factory, session, args, document); result.NotNil() {
		return result
	}

	// If we're here, then the document can't be added to a collection.
	derp.Report(derp.Internal(location, "Document could not be added to a collection", "url: "+objectID, document.Map()))

	// Return "success" to indicate that we don't need to requeue this task.
	return queue.Success()
}

// addToCollection_Context adds a document to the Collection named by its own "context" property
func addToCollection_Context(factory *service.Factory, session data.Session, args mapof.Any, document streams.Document) queue.Result {

	// Get the context defined in the document.
	context := document.Context()

	if context == "" {
		return queue.Result{}
	}

	return addToCollection_Continue(factory, session, args, context, document.ID(), document.InReplyTo().String())
}

// addToCollection_InReplyTo adds a document to the Collection named by the nearest ancestor that has a "context"
func addToCollection_InReplyTo(factory *service.Factory, session data.Session, args mapof.Any, document streams.Document) queue.Result {

	// Traverse the reply tree to find the closest ancestor with a `context`
	context, err := findRootContext(document, 5)

	// A load failure partway up the tree is (probably) transient, so requeue
	// instead of silently concluding that the document has no context.
	if err != nil {
		return requeue(err)
	}

	if context == "" {
		return queue.Result{}
	}

	return addToCollection_Continue(factory, session, args, context, document.ID(), document.InReplyTo().String())
}

// addToCollection_Continue resolves a context URL into a local Collection, then adds the document to it
func addToCollection_Continue(factory *service.Factory, session data.Session, args mapof.Any, contextID string, url string, inReplyTo string) queue.Result {

	const location = "consumer.addToCollection_Continue"

	actorID := args.GetString("actorId")

	// RULE: If the context is empty, then there's nothing to do.
	if contextID == "" {
		return queue.Result{}
	}

	// Parse the Collection from the URL
	locatorService := factory.Locator()
	userID, collectionID, err := locatorService.ParseCollection(contextID)

	// If the context cannot be parsed, then this is not a collection that we manage.
	if err != nil {
		return queue.Result{}
	}

	// Load the Collection from the database.  NotFound here is usually TRANSIENT: until
	// outbound sends are queued (POST-COMMIT-TASKS-DESIGN.md Phase 3), the sender fans out
	// synchronously while its own transaction is still open, so a context Collection minted
	// for a brand-new thread may not be committed yet when this task runs.  Return a
	// retryable Error — not Failure — so the add survives the race; a genuinely missing
	// Collection still dies after the queue's bounded retries.
	collectionService := factory.Collection()
	collection := model.NewCollection()

	if err := collectionService.LoadByID(session, userID, collectionID, &collection); err != nil {
		return queue.Error(derp.Wrap(err, location, "Loading collection", collectionID.Hex()))
	}

	// Check permissions to see if the actor is allowed to add to this collection
	if collection.NotWritable(actorID) {
		return queue.Failure(derp.Forbidden(location, "Actor does not have permission to add to this collection", "collectionID: "+collectionID.Hex(), "userID: "+userID.Hex(), "actorID: "+actorID))
	}

	// RULE: A conversation context is curated (FEP-7888): a document that names it has only
	// claimed to belong.  Its owner's rules decide, in code, so every context in the database is
	// covered whatever its stored Write policy.  A refusal is permanent and not an error.
	if collection.CollectionType == model.CollectionTypeContext {

		admission, err := factory.Stream().AdmitToContext(session, &collection, url, inReplyTo, actorID)

		if err != nil {
			return queue.Error(derp.Wrap(err, location, "Adding item to context", collectionID.Hex(), url))
		}

		// RULE: A reply whose parent has not arrived yet (out-of-order delivery) is asked about
		// again later, a bounded number of times, and then given up on
		if admission == service.ContextParentPending {

			if next, delayMinutes, retry := nextContextRetry(admission, args); retry {

				postcommit.Publish(
					session,
					factory.Queue(),
					"AddToCollection",
					next,
					queue.WithDelayMinutes(delayMinutes),
					queue.WithSignature(contextRetrySignature(next)),
				)

				return queue.Success()
			}

			log.Debug().Str("location", location).Str("url", url).Str("inReplyTo", inReplyTo).Msg("Parent never joined the context; giving up")
		}

		return queue.Success()
	}

	// Create a new CollectionItem record
	if err := collectionService.AddItem(session, &collection, url, inReplyTo); err != nil {
		return queue.Error(derp.Wrap(err, location, "Adding item to collection", collectionID.Hex(), userID.Hex(), url))
	}

	// Woot.
	return queue.Success()
}

// contextRetryDelays is how long each retry of a reply whose parent is not yet in its context
// waits, in minutes.  Its length is the number of retries.
var contextRetryDelays = []int{1, 10, 60}

// nextContextRetry returns the arguments and delay of the next retry of an AddToCollection task
// whose reply's parent has not joined its context yet, or FALSE when the retries are used up or
// the item was refused for any other reason.
// Only the arguments the task reads are carried, with the retry counter.
func nextContextRetry(admission service.ContextAdmission, args mapof.Any) (mapof.Any, int, bool) {

	// RULE: Only a parent that may still arrive is worth waiting for.  A refusal (an unrelated
	// claim, a closed thread, a blocked sender) is final.
	if admission != service.ContextParentPending {
		return nil, 0, false
	}

	attempt := max(args.GetInt("contextRetry"), 0)

	if attempt >= len(contextRetryDelays) {
		return nil, 0, false
	}

	next := mapof.Any{
		"hostname":     args.GetString("hostname"),
		"userId":       args.GetString("userId"),
		"actorId":      args.GetString("actorId"),
		"url":          args.GetString("url"),
		"contextRetry": attempt + 1,
	}

	return next, contextRetryDelays[attempt], true
}

// contextRetrySignature signs a retry by its document and its counter, so a retry never collides
// with the task that queued it, while the same retry reached by several recipients runs once
func contextRetrySignature(args mapof.Any) string {
	return "AddToCollection:" + args.GetString("hostname") + ":" + args.GetString("url") + ":retry:" + strconv.Itoa(args.GetInt("contextRetry"))
}

// findRootContext walks up the reply tree looking for a "context", giving up after "count" more hops
func findRootContext(document streams.Document, count int) (string, error) {

	const location = "consumer.findRootContext"

	// RULE: If this document has a context, then return it.
	if context := document.Context(); context != "" {
		return context, nil
	}

	// RULE: If we've reached the last iteration, exit here.
	if count == 0 {
		return "", nil
	}

	// Reach UP the reply tree
	inReplyTo := document.InReplyTo()

	// If no reply is defined, then abort
	if inReplyTo.IsNil() {
		return "", nil
	}

	// If the parent is a bare link, load it from its remote server.  Propagate any
	// load error so the caller can requeue instead of silently dropping the document.
	if inReplyTo.IsString() {

		parent, err := inReplyTo.Load()

		if err != nil {
			return "", derp.Wrap(err, location, "Loading parent document", "inReplyTo: "+inReplyTo.ID())
		}

		return findRootContext(parent, count-1)
	}

	// Otherwise the parent is already inlined, so recurse into it directly.
	return findRootContext(inReplyTo, count-1)
}
