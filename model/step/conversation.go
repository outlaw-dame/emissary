package step

import "github.com/benpate/rosetta/mapof"

// conversationTemplateRoles is the only templateRole that may use the conversation steps: the one the web
// conversation view declares.  RequiredModel alone would admit any Template that builds a User.
var conversationTemplateRoles = []string{"user-conversations"}

// SendConversationMessage is a Step that sends a reply in one of the signed-in User's conversations.
type SendConversationMessage struct{}

// NewSendConversationMessage returns a fully initialized SendConversationMessage object
func NewSendConversationMessage(stepInfo mapof.Any) (SendConversationMessage, error) {
	return SendConversationMessage{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step SendConversationMessage) Name() string {
	return "send-conversation-message"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
func (step SendConversationMessage) RequiredModel() string {
	return "Conversations"
}

// RequiredTemplateRoles returns the template roles that a Template MUST declare in order to use this Step.
func (step SendConversationMessage) RequiredTemplateRoles() []string {
	return conversationTemplateRoles
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step SendConversationMessage) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step SendConversationMessage) RequiredRoles() []string {
	return []string{}
}

// EditConversationMessage is a Step that edits the text and content warning of one of the signed-in User's own messages.
type EditConversationMessage struct{}

// NewEditConversationMessage returns a fully initialized EditConversationMessage object
func NewEditConversationMessage(stepInfo mapof.Any) (EditConversationMessage, error) {
	return EditConversationMessage{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step EditConversationMessage) Name() string {
	return "edit-conversation-message"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
func (step EditConversationMessage) RequiredModel() string {
	return "Conversations"
}

// RequiredTemplateRoles returns the template roles that a Template MUST declare in order to use this Step.
func (step EditConversationMessage) RequiredTemplateRoles() []string {
	return conversationTemplateRoles
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step EditConversationMessage) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step EditConversationMessage) RequiredRoles() []string {
	return []string{}
}

// VoteConversationPoll is a Step that casts the signed-in User's ballot on a poll in a message they received.
type VoteConversationPoll struct{}

// NewVoteConversationPoll returns a fully initialized VoteConversationPoll object
func NewVoteConversationPoll(stepInfo mapof.Any) (VoteConversationPoll, error) {
	return VoteConversationPoll{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step VoteConversationPoll) Name() string {
	return "vote-conversation-poll"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
func (step VoteConversationPoll) RequiredModel() string {
	return "Conversations"
}

// RequiredTemplateRoles returns the template roles that a Template MUST declare in order to use this Step.
func (step VoteConversationPoll) RequiredTemplateRoles() []string {
	return conversationTemplateRoles
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step VoteConversationPoll) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step VoteConversationPoll) RequiredRoles() []string {
	return []string{}
}

// MarkConversationRead is a Step that marks every message the signed-in User received in one conversation as read.
type MarkConversationRead struct{}

// NewMarkConversationRead returns a fully initialized MarkConversationRead object
func NewMarkConversationRead(stepInfo mapof.Any) (MarkConversationRead, error) {
	return MarkConversationRead{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step MarkConversationRead) Name() string {
	return "mark-conversation-read"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
func (step MarkConversationRead) RequiredModel() string {
	return "Conversations"
}

// RequiredTemplateRoles returns the template roles that a Template MUST declare in order to use this Step.
func (step MarkConversationRead) RequiredTemplateRoles() []string {
	return conversationTemplateRoles
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step MarkConversationRead) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step MarkConversationRead) RequiredRoles() []string {
	return []string{}
}
