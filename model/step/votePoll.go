package step

import "github.com/benpate/rosetta/mapof"

// VotePoll is a Step that records the signed-in User's ballot on the Stream's poll from the posted choice values.
type VotePoll struct{}

// NewVotePoll returns a fully initialized VotePoll object
func NewVotePoll(stepInfo mapof.Any) (VotePoll, error) {
	return VotePoll{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step VotePoll) Name() string {
	return "vote-poll"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step VotePoll) RequiredModel() string {
	return "Stream"
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step VotePoll) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step VotePoll) RequiredRoles() []string {
	return []string{}
}
