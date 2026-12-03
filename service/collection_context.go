package service

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

/******************************************
 * Context Membership (FEP-7888)
 ******************************************/

// contextOwner answers, for a local conversation context, the questions that its owner decides
// about a candidate item.  The Stream service provides the real one (Stream.contextOwner); tests
// provide their own.
type contextOwner struct {

	// loadRoot loads the Stream that started the context
	loadRoot func(session data.Session, streamID primitive.ObjectID, root *model.Stream) error

	// refusesReply returns TRUE when the item's parent is a local Stream that refuses replies
	refusesReply func(session data.Session, inReplyTo string) (bool, error)

	// senderFiltered returns TRUE when the context owner's rules block or mute the sender
	senderFiltered func(session data.Session, ownerID primitive.ObjectID, actorID string) (bool, error)
}

// AdmitToContext adds itemURI to a local conversation context only when the context's owner would
// accept it, and reports whether it did.  A document that names a context has only CLAIMED to
// belong to it (FEP-7888: "you SHOULD NOT assume that an object has been accepted into that
// collection simply because it declares context"), so membership is decided here, in code, for
// every context in the database whatever its stored Write policy:
//
//   - The item replies to something already in this context (or to the Stream that started it).
//   - The Stream that started the context still accepts replies, and so does the item's parent,
//     when that parent is a local Stream.
//   - The sender is neither blocked nor muted by the context's owner.
//
// A refusal is not an error: the item is simply left out.  Adding is idempotent (SaveUnique).
func (service *Collection) AdmitToContext(session data.Session, collection *model.Collection, itemURI string, inReplyTo string, actorID string, owner contextOwner) (bool, error) {

	const location = "service.Collection.AdmitToContext"

	// RULE: Only a conversation context that a local Stream started takes items through this path
	if (collection.CollectionType != model.CollectionTypeContext) ||
		(collection.ParentType != model.CollectionParentTypeStream) ||
		collection.ParentID.IsZero() {
		return false, nil
	}

	// RULE: Only a reply, from a known sender, can join a thread.  The top-level post is added
	// when the context is created, and never through here.
	if (itemURI == "") || (inReplyTo == "") || (itemURI == inReplyTo) || (actorID == "") {
		return false, nil
	}

	// The Stream that started the context, whose policy and author decide
	root := model.NewStream()

	if err := owner.loadRoot(session, collection.ParentID, &root); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, location, "Loading the Stream that started the context", "streamId: "+collection.ParentID.Hex())
	}

	// RULE: A thread whose top-level post no longer accepts replies takes none
	if !root.AcceptsReplies() {
		return false, nil
	}

	// RULE: The item must reply to something already in this thread
	if inReplyTo != root.ActivityPubURL() {

		isMember, err := service.HasItem(session, collection, inReplyTo)

		if err != nil {
			return false, derp.Wrap(err, location, "Checking that the parent is in the context", "collectionId: "+collection.CollectionID.Hex())
		}

		if !isMember {
			return false, nil
		}
	}

	// RULE: A local parent that refuses replies keeps them out of the thread too
	refused, err := owner.refusesReply(session, inReplyTo)

	if err != nil {
		return false, derp.Wrap(err, location, "Checking the parent's reply policy", "inReplyTo: "+inReplyTo)
	}

	if refused {
		return false, nil
	}

	// RULE: The context's owner decides who may join their thread
	filtered, err := owner.senderFiltered(session, collection.UserID, actorID)

	if err != nil {
		return false, derp.Wrap(err, location, "Checking the owner's rules", "actorId: "+actorID)
	}

	if filtered {
		return false, nil
	}

	if err := service.AddItem(session, collection, itemURI, inReplyTo); err != nil {
		return false, derp.Wrap(err, location, "Adding item to context", "collectionId: "+collection.CollectionID.Hex(), "item: "+itemURI)
	}

	return true, nil
}

// AdmitToContextURL is AdmitToContext for the context published at contextURL.  A context on
// another server, one that no longer exists, or a collection that is not a context, admits nothing.
func (service *Collection) AdmitToContextURL(session data.Session, contextURL string, itemURI string, inReplyTo string, actorID string, owner contextOwner) (bool, error) {

	const location = "service.Collection.AdmitToContextURL"

	if contextURL == "" {
		return false, nil
	}

	collection := model.NewCollection()

	if err := service.LoadLocalByURL(session, contextURL, &collection); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, location, "Loading context collection", "context: "+contextURL)
	}

	return service.AdmitToContext(session, &collection, itemURI, inReplyTo, actorID, owner)
}

// HasItem returns TRUE when the provided Collection lists itemURI
func (service *Collection) HasItem(session data.Session, collection *model.Collection, itemURI string) (bool, error) {

	item := model.NewCollectionItem()

	if err := service.collectionItemService.LoadByURI(session, collection.CollectionID, itemURI, &item); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, "service.Collection.HasItem", "Loading CollectionItem", "collectionId: "+collection.CollectionID.Hex(), "uri: "+itemURI)
	}

	return true, nil
}

/******************************************
 * The Stream service decides for a context's owner
 ******************************************/

// contextOwner returns the questions a context's owner decides, answered from the database
func (service *Stream) contextOwner() contextOwner {
	return contextOwner{
		loadRoot:     service.LoadByID,
		refusesReply: service.RefusesReply,
		senderFiltered: func(session data.Session, ownerID primitive.ObjectID, actorID string) (bool, error) {

			// A blocked or muted actor, or one on a blocked or muted domain, does not join
			disposition, err := service.ruleService.DispositionForKeys(session, ownerID, model.ActorMatchKeys(actorID), time.Now().Unix())

			if err != nil {
				return false, err
			}

			return disposition.IsFiltered(), nil
		},
	}
}

// AdmitToContext adds itemURI to a local conversation context when its owner would accept it.
// See Collection.AdmitToContext for the rules.
func (service *Stream) AdmitToContext(session data.Session, collection *model.Collection, itemURI string, inReplyTo string, actorID string) (bool, error) {
	return service.collectionService.AdmitToContext(session, collection, itemURI, inReplyTo, actorID, service.contextOwner())
}
