package step

import "github.com/benpate/rosetta/mapof"

// EditPoll is a Step that reads a poll from the posted form onto a new Stream: up to four poll-option values, poll-expires-in (seconds), poll-multiple, and poll-hide-totals.
type EditPoll struct{}

// NewEditPoll returns a fully initialized EditPoll object
func NewEditPoll(stepInfo mapof.Any) (EditPoll, error) {
	return EditPoll{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step EditPoll) Name() string {
	return "edit-poll"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step EditPoll) RequiredModel() string {
	return "Stream"
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step EditPoll) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step EditPoll) RequiredRoles() []string {
	return []string{}
}
