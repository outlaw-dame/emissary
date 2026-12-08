package build

import (
	"bytes"
	"html/template"
	"net/http"
	"strconv"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/cacheheader"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/schema"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// conversationsTemplateRole is both the ID an app may give its Template and the templateRole any
// Template declares to serve a User's conversations
const conversationsTemplateRole = "user-conversations"

// Conversations is a builder for the @user/conversations page
type Conversations struct {
	_user *model.User
	CommonWithTemplate
}

// NewConversations returns a fully initialized `Conversations` builder
func NewConversations(factory Factory, session data.Session, request *http.Request, response http.ResponseWriter, user *model.User, actionID string) (Conversations, error) {

	const location = "build.NewConversations"

	// Load the Template: the app that ships one under this ID first, otherwise any Template that
	// plays the user-conversations role for a User's conversations
	template, err := factory.Template().LoadByRole(conversationsTemplateRole, "Conversations")

	if err != nil {
		return Conversations{}, derp.Wrap(err, location, "Loading template")
	}

	// Create the underlying Common builder
	common, err := NewCommonWithTemplate(factory, session, request, response, template, user, actionID)

	if err != nil {
		return Conversations{}, derp.Wrap(err, location, "Creating common builder")
	}

	// Enforce user permissions on the requested action
	if !common.UserCan(actionID) {
		if common._authorization.IsAuthenticated() {
			return Conversations{}, derp.Forbidden(location, "Forbidden", "User is authenticated, but this action is not allowed", actionID)
		} else {
			return Conversations{}, derp.Unauthorized(location, "Anonymous user is not authorized to perform this action", user.ProfileURL, actionID)
		}
	}

	return Conversations{
		_user:              user,
		CommonWithTemplate: common,
	}, nil
}

/******************************************
 * Renderer Interface
 ******************************************/

// Render generates the string value for this Conversations
func (w Conversations) Render() (template.HTML, error) {

	var buffer bytes.Buffer

	// Execute step (write HTML to buffer, update context)
	status := Pipeline(w._action.Steps).Get(w._factory, &w, &buffer)

	if status.Error != nil {
		return "", derp.Wrap(status.Error, "build.Conversations.Render", "Generating HTML", w._request.URL.String())
	}

	// Success!
	status.Apply(w._response)
	return template.HTML(buffer.String()), nil // #nosec G203 -- buffer holds the action pipeline's own rendered output, already escaped by html/template
}

// View executes a separate view for this Conversations
func (w Conversations) View(actionID string) (template.HTML, error) {

	builder, err := NewConversations(w._factory, w._session, w._request, w._response, w._user, actionID)

	if err != nil {
		return template.HTML(""), derp.Wrap(err, "build.Conversations.View", "Creating Conversations builder")
	}

	return builder.Render()
}

// NavigationID returns the ID to use for highlighing navigation menus
func (w Conversations) NavigationID() string {
	return "conversations"
}

// PageTitle returns the human-friendly title to display at the top of the page. Implements the Builder interface.
func (w Conversations) PageTitle() string {
	return w._user.DisplayName
}

// BasePath returns the URL path of this object, without any action. Implements the Builder interface.
func (w Conversations) BasePath() string {
	return "/@me/conversations"
}

// Permalink returns the permanent URL of the record being built. Implements the Builder interface.
func (w Conversations) Permalink() string {
	return w.Host() + "/@me/conversations"
}

// Token returns the URL token of the record being built. Implements the Builder interface.
func (w Conversations) Token() string {
	return "conversations"
}

// object returns the model object being built. Implements the Builder interface.
func (w Conversations) object() data.Object {
	return w._user
}

// objectID returns the unique ID of the object being built. Implements the Builder interface.
func (w Conversations) objectID() primitive.ObjectID {
	return w._user.UserID
}

// objectType returns the name of the model type being built. Implements the Builder interface.
func (w Conversations) objectType() string {
	return "User"
}

// schema returns the rosetta schema that validates this object. Implements the Builder interface.
func (w Conversations) schema() schema.Schema {
	return schema.New(model.UserSchema())
}

// service returns the ModelService that backs this Builder. Implements the Builder interface.
func (w Conversations) service() service.ModelService {
	return w._factory.User()
}

// templateRole returns the role this Template plays, which chooses the child template. Implements the Builder interface.
func (w Conversations) templateRole() string {
	return "conversations"
}

// clone returns a copy of this Builder, pointed at a different action. Implements the Builder interface.
func (w Conversations) clone(action string) (Builder, error) {
	return NewConversations(w._factory, w._session, w._request, w._response, w._user, action)
}

/******************************************
 * Data Accessors
 ******************************************/

// UserID returns the unique ID of the User whose conversations are being built, as a string
func (w Conversations) UserID() string {
	return w._user.UserID.Hex()
}

// ActorURL returns the ActivityPub URL of the User whose conversations are being built
func (w Conversations) ActorURL() string {
	return w.Host() + "/@" + w._user.UserID.Hex()
}

// Myself returns TRUE if the current user is viewing their own profile
func (w Conversations) Myself() bool {
	return w._authorization.UserID == w._user.UserID
}

// Username returns the username of the Conversations being built
func (w Conversations) Username() string {
	return w._user.Username
}

// DisplayName returns the display name of the Conversations being built
func (w Conversations) DisplayName() string {
	return w._user.DisplayName
}

// ProfileURL returns the profile URL of the Conversations being built
func (w Conversations) ProfileURL() string {
	return w._user.ProfileURL
}

// IconURL returns the icon URL of the Conversations being built
func (w Conversations) IconURL() string {
	return w._user.ActivityPubIconURL()
}

/******************************************
 * Conversations Methods
 ******************************************/

// signedInUser returns the User whose conversations may be read: the signed-in User, and only when this
// page is their own.  The ID comes from the session, never from the request, so a template cannot be
// pointed at someone else's messages.  It is nil for a visitor, or for any other User's page.
func (w Conversations) signedInUser() *model.User {

	if w._user == nil || w._authorization.UserID.IsZero() || (w._authorization.UserID != w._user.UserID) {
		return nil
	}

	return w._user
}

// Threads lists the signed-in User's conversations, newest first, one for each other person or group.
// Each has its participants, a plain-text snippet of the newest message, its time, and whether anything
// in it is unread.  It is empty for anyone but the User whose page this is.
func (w Conversations) Threads() ([]service.ConversationThread, error) {

	user := w.signedInUser()

	if user == nil {
		return []service.ConversationThread{}, nil
	}

	result, err := w._factory.Conversation().Threads(w._session, user, service.ConversationThreadsPageSize)

	if err != nil {
		return nil, derp.Wrap(err, "build.Conversations.Threads", "Listing conversations")
	}

	return result, nil
}

// Thread returns one conversation with its newest messages, oldest first.  The ID is one that Threads
// returned.  An ID that is malformed, that belongs to another User, or that does not exist gives the same
// empty view (see ConversationView.IsEmpty), so nothing says which thread IDs exist.
func (w Conversations) Thread(threadID string) (service.ConversationView, error) {

	user := w.signedInUser()

	if user == nil {
		return service.ConversationView{}, nil
	}

	result, err := w._factory.Conversation().Thread(w._session, user, threadID)

	if err != nil {
		return service.ConversationView{}, derp.Wrap(err, "build.Conversations.Thread", "Loading conversation")
	}

	return result, nil
}

// ThreadChange tells a thread's live refresh whether anything newer than the page's cursor (the Cursor of the
// ConversationView it drew) has arrived.  The cursor comes straight from the query string, so it is text here;
// one that is not a whole, non-negative number is treated as zero, which only makes the answer "changed".  It
// reads only the newest message of the signed-in User's own thread, answers an empty result for anything that
// is not theirs, and is never cached.
func (w Conversations) ThreadChange(threadID string, cursor string) (service.ConversationChange, error) {

	w._response.Header().Set("Cache-Control", cacheheader.DirectiveNoStore)

	user := w.signedInUser()

	if user == nil {
		return service.ConversationChange{}, nil
	}

	result, err := w._factory.Conversation().Changed(w._session, user, threadID, parseCursor(cursor))

	if err != nil {
		return service.ConversationChange{}, derp.Wrap(err, "build.Conversations.ThreadChange", "Checking conversation")
	}

	return result, nil
}

// parseCursor reads a page's cursor from the query string.  Anything that is not a whole, non-negative number is zero.
func parseCursor(cursor string) int64 {

	result, err := strconv.ParseInt(cursor, 10, 64)

	if err != nil || result < 0 {
		return 0
	}

	return result
}

// debug writes this Builder's state to the console. Implements the Builder interface.
func (w Conversations) debug() {
	log.Debug().Interface("object", w.object()).Msg("builder_Conversations")
}
