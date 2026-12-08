package build

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// conversationsFactory is a Factory that counts how often a template reaches the Conversation service, so a
// test can tell whether a request got past the builder's own checks.  Anything else it is asked for panics.
type conversationsFactory struct {
	Factory
	reached int
}

func (factory *conversationsFactory) Conversation() *service.Conversation {
	factory.reached++
	return &service.Conversation{}
}

// newTestConversations returns the Conversations builder for `owner`'s page, as seen by `viewer`
// (the zero ID is a visitor who is not signed in)
func newTestConversations(factory Factory, owner *model.User, viewer primitive.ObjectID, request *http.Request) Conversations {

	return Conversations{
		_user: owner,
		CommonWithTemplate: CommonWithTemplate{
			Common: Common{
				_factory:       factory,
				_request:       request,
				_response:      httptest.NewRecorder(),
				_authorization: model.Authorization{UserID: viewer},
			},
		},
	}
}

func newTestOwner() *model.User {
	owner := model.NewUser()
	owner.UserID = primitive.NewObjectID()
	return &owner
}

// TestConversations_ThreadsOnlyForTheirOwner confirms a visitor, and a different signed-in User, are given
// nothing and never reach the service, so another User's conversations cannot be listed or read by ID
func TestConversations_ThreadsOnlyForTheirOwner(t *testing.T) {

	owner := newTestOwner()

	for name, viewer := range map[string]primitive.ObjectID{
		"a visitor":         primitive.NilObjectID,
		"another signed-in": primitive.NewObjectID(),
	} {
		factory := &conversationsFactory{}
		builder := newTestConversations(factory, owner, viewer, httptest.NewRequest(http.MethodGet, "/@me/conversations", nil))

		threads, err := builder.Threads()
		require.NoError(t, err, name)
		require.Empty(t, threads, name)

		view, err := builder.Thread("c_aHR0cHM6Ly9iLmV4YW1wbGUvQGJvYg")
		require.NoError(t, err, name)
		require.True(t, view.IsEmpty(), name)

		require.Zero(t, factory.reached, name+": the service is never asked")
	}
}

// TestConversations_ThreadChangeOnlyForTheirOwner confirms the live refresh check never reaches the service for
// a visitor or another User, and that its answer is never cached
func TestConversations_ThreadChangeOnlyForTheirOwner(t *testing.T) {

	owner := newTestOwner()

	for name, viewer := range map[string]primitive.ObjectID{
		"a visitor":         primitive.NilObjectID,
		"another signed-in": primitive.NewObjectID(),
	} {
		factory := &conversationsFactory{}
		builder := newTestConversations(factory, owner, viewer, httptest.NewRequest(http.MethodGet, "/@me/conversations", nil))

		change, err := builder.ThreadChange("c_aHR0cHM6Ly9iLmV4YW1wbGUvQGJvYg", "5")
		require.NoError(t, err, name)
		require.Equal(t, service.ConversationChange{}, change, name)
		require.Zero(t, factory.reached, name+": the service is never asked")
		require.Equal(t, "no-store", builder._response.Header().Get("Cache-Control"), name)
	}

	factory := &conversationsFactory{}
	builder := newTestConversations(factory, owner, owner.UserID, httptest.NewRequest(http.MethodGet, "/@me/conversations", nil))
	require.Panics(t, func() { _, _ = builder.ThreadChange("c_aHR0cHM6Ly9iLmV4YW1wbGUvQGJvYg", "5") })
	require.Equal(t, 1, factory.reached)
}

// TestParseCursor confirms a cursor from the query string is a whole, non-negative number or zero
func TestParseCursor(t *testing.T) {

	for text, want := range map[string]int64{
		"1780000000123":        1780000000123,
		"0":                    0,
		"":                     0,
		"-5":                   0,
		"12.5":                 0,
		"abc":                  0,
		"99999999999999999999": 0,
	} {
		require.Equal(t, want, parseCursor(text), text)
	}
}

// TestConversations_ThreadsReachTheServiceForTheOwner confirms the owner's own request is the one that goes
// on to the service, which scopes by the signed-in User's ID
func TestConversations_ThreadsReachTheServiceForTheOwner(t *testing.T) {

	owner := newTestOwner()
	factory := &conversationsFactory{}
	builder := newTestConversations(factory, owner, owner.UserID, httptest.NewRequest(http.MethodGet, "/@me/conversations", nil))

	// An empty service has no database, so it stops there: reaching it is the whole point
	require.Panics(t, func() { _, _ = builder.Threads() })
	require.Equal(t, 1, factory.reached)
	require.Panics(t, func() { _, _ = builder.Thread("c_aHR0cHM6Ly9iLmV4YW1wbGUvQGJvYg") })
	require.Equal(t, 2, factory.reached)
}

// postRequest returns a form POST
func postRequest(values url.Values) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/@me/conversations/send", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

// run applies the behavior a step returned and returns the result
func run(behavior PipelineBehavior) PipelineResult {
	result := NewPipelineResult()
	behavior(&result)
	return result
}

// TestConversationSteps_RefuseAnyoneButTheOwner runs every conversation step as a visitor, as another User,
// and on a builder that is not a Conversations builder: none gets as far as the service
func TestConversationSteps_RefuseAnyoneButTheOwner(t *testing.T) {

	owner := newTestOwner()
	form := url.Values{"thread": {"c_x"}, "message": {primitive.NewObjectID().Hex()}, "text": {"hello"}, "choice": {"0"}}

	steps := map[string]Step{
		"send":      StepSendConversationMessage{},
		"edit":      StepEditConversationMessage{},
		"vote":      StepVoteConversationPoll{},
		"mark read": StepMarkConversationRead{},
	}

	for name, step := range steps {

		// A visitor
		factory := &conversationsFactory{}
		builder := newTestConversations(factory, owner, primitive.NilObjectID, postRequest(form))
		result := run(step.Post(builder, nil))
		require.True(t, result.Halt, name)
		require.Equal(t, http.StatusUnauthorized, derp.ErrorCode(result.Error), name)
		require.Zero(t, factory.reached, name)

		// Another signed-in User on the owner's page
		builder = newTestConversations(factory, owner, primitive.NewObjectID(), postRequest(form))
		result = run(step.Post(builder, nil))
		require.True(t, result.Halt, name)
		require.Equal(t, http.StatusForbidden, derp.ErrorCode(result.Error), name)
		require.Zero(t, factory.reached, name)

		// A builder for something else
		result = run(step.Post(Stream{}, nil))
		require.True(t, result.Halt, name)
		require.Error(t, result.Error, name)
		require.Zero(t, factory.reached, name)

		// Nothing happens on a GET
		require.Nil(t, step.Get(builder, nil), name)
	}
}

// TestConversationSteps_OwnerReachesTheService confirms the owner's POST is the one that is carried out, and
// that a body that does not parse is refused before then
func TestConversationSteps_OwnerReachesTheService(t *testing.T) {

	owner := newTestOwner()
	form := url.Values{"thread": {"c_x"}, "message": {primitive.NewObjectID().Hex()}, "text": {"hello"}}

	factory := &conversationsFactory{}
	builder := newTestConversations(factory, owner, owner.UserID, postRequest(form))
	result := run(StepSendConversationMessage{}.Post(builder, nil))
	require.Equal(t, 1, factory.reached)
	require.True(t, result.Halt, "a thread that is not there stops the pipeline with a message the person can read")

	factory = &conversationsFactory{}
	request := httptest.NewRequest(http.MethodPost, "/@me/conversations/send", strings.NewReader("x"))
	request.Header.Set("Content-Type", "text/plain")
	builder = newTestConversations(factory, owner, owner.UserID, request)
	result = run(StepSendConversationMessage{}.Post(builder, nil))
	require.True(t, result.Halt)
	require.Error(t, result.Error)
	require.Zero(t, factory.reached)
}

// TestConversationSteps_VoteRefusesBadChoices confirms a ballot with a non-numeric choice is refused before the service
func TestConversationSteps_VoteRefusesBadChoices(t *testing.T) {

	owner := newTestOwner()
	factory := &conversationsFactory{}
	builder := newTestConversations(factory, owner, owner.UserID, postRequest(url.Values{"message": {"r_x"}, "choice": {"one"}}))

	result := run(StepVoteConversationPoll{}.Post(builder, nil))
	require.True(t, result.Halt)
	require.Zero(t, factory.reached)
}

// TestConversationSteps_AreRestrictedToTheConversationRole confirms no Template may use a conversation step
// unless it declares the user-conversations role and builds Conversations
func TestConversationSteps_AreRestrictedToTheConversationRole(t *testing.T) {

	for name, parsed := range map[string]interface {
		RequiredModel() string
		RequiredTemplateRoles() []string
	}{
		"send":      step.SendConversationMessage{},
		"edit":      step.EditConversationMessage{},
		"vote":      step.VoteConversationPoll{},
		"mark read": step.MarkConversationRead{},
	} {
		require.Equal(t, "Conversations", parsed.RequiredModel(), name)
		require.Equal(t, []string{"user-conversations"}, parsed.RequiredTemplateRoles(), name)
	}
}
