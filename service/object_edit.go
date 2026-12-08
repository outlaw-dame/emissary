package service

import (
	"net/url"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A direct or group message is one of its author's Objects, addressed only to the conversation's
// participants.  Editing one changes its stored note with one conditional update and sends an Update
// of it through the author's outbox, with the note's own `to` and `cc`, so the edit reaches the same
// people the message did, and no one else.  This is how Mastodon federates an edit of a
// direct-visibility status: the audience never changes on edit.

// propertySensitive is Mastodon's ActivityPub extension that marks a note as behind a content warning
const propertySensitive = "sensitive"

// ObjectEdit names the properties an edit writes into a stored Object's value, and those it removes
type ObjectEdit struct {
	Set   mapof.Any
	Unset []string
}

// NewDirectNoteEdit describes an edit of a direct message's text and content warning, dated `now`.
// It never names the note's addressing, tags, or poll, so those stay exactly as they were sent.
func NewDirectNoteEdit(contentHTML string, spoilerText string, now time.Time) ObjectEdit {

	result := ObjectEdit{
		Set: mapof.Any{
			vocab.PropertyContent: contentHTML,
			vocab.PropertyUpdated: now.UTC().Format(time.RFC3339),
		},
	}

	// Mastodon shows "summary" as the content warning, and reads its own "sensitive" extension
	if spoilerText == "" {
		result.Unset = []string{vocab.PropertySummary, propertySensitive}
	} else {
		result.Set[vocab.PropertySummary] = spoilerText
		result.Set[propertySensitive] = true
	}

	return result
}

// Apply writes the edit into a value in memory, exactly as ObjectEditValue writes it into the database
func (edit ObjectEdit) Apply(value mapof.Any) {

	for key, item := range edit.Set {
		value[key] = item
	}

	for _, key := range edit.Unset {
		delete(value, key)
	}
}

// DirectUpdate builds the Update of a direct message's stored note (or Question), addressed exactly as
// the message is: its own `to` and `cc`, and never Public or a followers collection
func DirectUpdate(value mapof.Any) streams.Document {

	activity := mapof.Any{
		vocab.AtContext:      vocab.ContextTypeActivityStreams,
		vocab.PropertyType:   vocab.ActivityTypeUpdate,
		vocab.PropertyActor:  value.GetString(vocab.PropertyAttributedTo),
		vocab.PropertyObject: value,
	}

	for _, property := range []string{vocab.PropertyTo, vocab.PropertyCC} {
		if recipients, ok := value[property]; ok {
			activity[property] = recipients
		}
	}

	return streams.NewDocument(activity)
}

// addressesFollowers returns TRUE when any of a document's recipients is a followers collection,
// which Emissary and Mastodon both serve at ".../followers"
func addressesFollowers(document streams.Document) bool {

	for _, recipient := range document.Recipients() {
		if isFollowersAddress(recipient) {
			return true
		}
	}

	return false
}

// actorPathRoots are the path segments that servers put in front of a person's name, as in
// "/users/alice".  A person who is named "followers" lives at "/users/followers", which must not be
// mistaken for a followers collection.  Only the two-segment form "/<root>/followers" is exempt.
var actorPathRoots = map[string]bool{"users": true, "user": true, "u": true, "actors": true, "actor": true, "accounts": true, "people": true, "profiles": true, "ap": true}

// isFollowersAddress returns TRUE when one recipient is a followers collection, which Emissary and
// Mastodon both serve at ".../followers" beneath the actor.  The address of a person who happens to be
// named "followers" is not one.
func isFollowersAddress(recipient string) bool {

	parsed, err := url.Parse(recipient)

	if err != nil {
		return false
	}

	segments := strings.Split(strings.Trim(parsed.Path, "/"), "/")

	if segments[len(segments)-1] != "followers" {
		return false
	}

	// A person's profile is only "/<root>/<name>", two segments long.  Anything longer that ends in
	// "followers" is a collection, even when the actor is named like a root ("/users/users/followers").
	if (len(segments) == 2) && actorPathRoots[segments[0]] {
		return false
	}

	return true
}

// LoadOwnedByURL loads one of a User's own Objects by its URL.  An URL that names another User's
// Object, another server's, or nothing at all is not found, so no caller can reach a message by
// naming someone else's.
func (service *Object) LoadOwnedByURL(session data.Session, userID primitive.ObjectID, objectURL string, result *model.Object) error {

	const location = "service.Object.LoadOwnedByURL"

	ownerID, objectID, err := service.locatorService.ParseObject(objectURL)

	if err != nil {
		return derp.NotFound(location, "Not an Object on this server", objectURL)
	}

	// RULE: Only the Object's own author reaches it here
	if userID.IsZero() || (ownerID != userID) {
		return derp.NotFound(location, "Object not found", objectURL)
	}

	return service.LoadByID(session, userID, objectID, result)
}

// EditValue writes an edit into one of a User's Objects with one conditional update, matched on its
// owner and on its not being deleted, and replaces the Object's value in memory with the value as
// stored afterwards.  Only the properties the edit names change, so a text edit and a poll's tally
// written at the same moment on two servers both survive, in either order.
func (service *Object) EditValue(session data.Session, object *model.Object, edit ObjectEdit) error {

	const location = "service.Object.EditValue"

	stored, matched, err := service.editValue(session.Context(), service.collection(session), object.UserID, object.ObjectID, edit.Set, edit.Unset, time.Now().UnixMilli())

	if err != nil {
		return derp.Wrap(err, location, "Editing object", object.ObjectID)
	}

	if !matched {
		return derp.NotFound(location, "Object not found", object.ObjectID)
	}

	// The stored value carries every other writer's changes too; a caller that cannot read it back
	// (a test's stand-in) gets the edit applied to the copy it loaded
	if stored != nil {
		object.Value = stored
	} else {
		edit.Apply(object.Value)
	}

	return nil
}

// EditAddressed writes an edit into one of a User's direct messages with one conditional update, then
// puts an Update of it into the User's outbox, addressed to the message's own recipients.  The Object
// in memory is replaced with the value as stored.  It returns the Update's URL.
func (service *Object) EditAddressed(session data.Session, object *model.Object, edit ObjectEdit) (string, error) {

	const location = "service.Object.EditAddressed"

	document := streams.NewDocument(object.Value)

	// RULE: Only an addressed note or poll is edited here.  Public posts are Streams.
	if document.IsPublic() {
		return "", derp.NotImplemented(location, "Public notes are not supported at this time.")
	}

	// RULE: A followers collection is an audience too.  A stored message that names one is not a direct
	// message, so it is refused instead of being sent to everyone who follows the author.
	if addressesFollowers(document) {
		return "", derp.BadRequest(location, "Only direct messages can be edited", "addressed to followers")
	}

	switch document.Type() {
	case vocab.ObjectTypeNote, vocab.ActivityTypeQuestion:
	default:
		return "", derp.BadRequest(location, "Only direct messages can be edited", document.Type())
	}

	if err := service.EditValue(session, object, edit); err != nil {
		return "", derp.Wrap(err, location, "Editing object", object.ObjectID)
	}

	// Deliver the Update to the message's participants alone (post-commit, through the outbox)
	activityURL, err := service.outbox2Service.PutUserActivity(session, object.UserID, DirectUpdate(object.Value))

	if err != nil {
		return "", derp.Wrap(err, location, "Putting Update into outbox", object.ObjectID)
	}

	// Emissary reads its own messages back through the document cache, so drop the copy that holds
	// the text as it was.  Reported, not returned: the edit is saved and already on its way.
	if service.activityStreamService != nil {
		if err := service.activityStreamService.Delete(document.ID()); err != nil {
			derp.Report(derp.Wrap(err, location, "Removing edited message from cache", object.ObjectID))
		}
	}

	// The sender's other apps redraw the conversation
	if document.Type() == vocab.ObjectTypeNote {
		service.publishDirectMessageSent(session, object)
	}

	return activityURL, nil
}
