package build

import (
	"io"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/tools/formdata"
	"github.com/benpate/derp"
)

// The conversation steps write the signed-in User's own direct and group messages.  They share three
// rules, which conversationSession enforces for all of them:
//
//   - They run on POST only, from a form on this site.  The server's cross-origin protection refuses a
//     browser POST from another origin before it gets here, and the steps read only the request body, so a
//     crafted link cannot add to a field.
//   - They work for the signed-in User and no one else.  The User comes from the builder, never from a
//     form field, and every lookup is scoped by that ID in the Conversation service.
//   - A thread or message that is not the User's, or that never existed, answers with the same message.

// conversationSession returns the Conversations builder and the signed-in User it works for, or a Halt
// to return.  The route's User must be the signed-in User, so the steps cannot be run against someone else's
// conversations even from a template that forgot to restrict the action to "self".
func conversationSession(builder Builder, location string) (Conversations, url.Values, *PipelineBehavior) {

	conversations, ok := builder.(Conversations)

	if !ok {
		halt := Halt().WithError(derp.Internal(location, "Conversation steps can only be used on the User's conversations"))
		return Conversations{}, nil, &halt
	}

	if !builder.IsAuthenticated() {
		halt := Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
		return Conversations{}, nil, &halt
	}

	if conversations._user == nil || (builder.AuthenticatedID() != conversations._user.UserID) {
		halt := Halt().WithError(derp.Forbidden(location, "Conversations belong to their own User"))
		return Conversations{}, nil, &halt
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		halt := Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
		return Conversations{}, nil, &halt
	}

	return conversations, values, nil
}

// conversationFailure turns an error from the Conversation service into the step's result: a message
// the person can read for a refusal, and an error for anything else
func conversationFailure(builder Builder, err error, location string) PipelineBehavior {

	if derp.IsClientError(err) {
		return Halt().WithError(WrapInlineError(builder.response(), derp.Validation(derp.RootMessage(err))))
	}

	return Halt().WithError(derp.Wrap(err, location, "Updating conversation"))
}

/******************************************
 * send-conversation-message
 ******************************************/

// StepSendConversationMessage is a Step that sends a reply in one of the signed-in User's conversations.
type StepSendConversationMessage step.SendConversationMessage

// Get does nothing. Implements the Step interface.
func (s StepSendConversationMessage) Get(_ Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post sends the posted `text` (and optional `spoiler`) to the thread named by `thread`.  Who receives it
// is read from the User's own messages in that thread, and the posted values name nothing else.
func (s StepSendConversationMessage) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepSendConversationMessage.Post"

	conversations, values, halt := conversationSession(builder, location)

	if halt != nil {
		return *halt
	}

	err := conversations._factory.Conversation().Send(builder.session(), conversations._user, values.Get("thread"), values.Get("text"), values.Get("spoiler"))

	if err != nil {
		return conversationFailure(builder, err, location)
	}

	return Continue()
}

/******************************************
 * edit-conversation-message
 ******************************************/

// StepEditConversationMessage is a Step that edits one of the signed-in User's own messages.
type StepEditConversationMessage step.EditConversationMessage

// Get does nothing. Implements the Step interface.
func (s StepEditConversationMessage) Get(_ Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post replaces the text and content warning of the message named by `message` with the posted `text`
// and `spoiler`.  Only the User's own messages are found, so no one can edit another person's.
func (s StepEditConversationMessage) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepEditConversationMessage.Post"

	conversations, values, halt := conversationSession(builder, location)

	if halt != nil {
		return *halt
	}

	err := conversations._factory.Conversation().Edit(builder.session(), conversations._user, values.Get("message"), values.Get("text"), values.Get("spoiler"))

	if err != nil {
		return conversationFailure(builder, err, location)
	}

	return Continue()
}

/******************************************
 * vote-conversation-poll
 ******************************************/

// StepVoteConversationPoll is a Step that votes on a poll in a message the signed-in User received.
type StepVoteConversationPoll step.VoteConversationPoll

// Get does nothing. Implements the Step interface.
func (s StepVoteConversationPoll) Get(_ Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post casts a ballot on the poll in the message named by `message`, from every posted `choice` (an
// option's index).  The Poll service applies the rules Mastodon does, as it does for the API.
func (s StepVoteConversationPoll) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepVoteConversationPoll.Post"

	conversations, values, halt := conversationSession(builder, location)

	if halt != nil {
		return *halt
	}

	choices := make([]int, 0, len(values["choice"]))

	for _, value := range values["choice"] {

		choice, err := strconv.Atoi(strings.TrimSpace(value))

		if err != nil {
			return Halt().WithError(WrapInlineError(builder.response(), derp.Validation("Unrecognized poll choice")))
		}

		choices = append(choices, choice)
	}

	slices.Sort(choices)

	if err := conversations._factory.Conversation().Vote(builder.session(), conversations._user, values.Get("message"), choices); err != nil {
		return conversationFailure(builder, err, location)
	}

	return Continue()
}

/******************************************
 * mark-conversation-read
 ******************************************/

// StepMarkConversationRead is a Step that marks a conversation's received messages as read.
type StepMarkConversationRead step.MarkConversationRead

// Get does nothing. Implements the Step interface.
func (s StepMarkConversationRead) Get(_ Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post marks every message the User received in the thread named by `thread` as read.
func (s StepMarkConversationRead) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepMarkConversationRead.Post"

	conversations, values, halt := conversationSession(builder, location)

	if halt != nil {
		return *halt
	}

	if err := conversations._factory.Conversation().MarkRead(builder.session(), conversations._user, values.Get("thread")); err != nil {
		return conversationFailure(builder, err, location)
	}

	return Continue()
}
