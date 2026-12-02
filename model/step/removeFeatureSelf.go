package step

import (
	"github.com/benpate/rosetta/mapof"
)

// RemoveFeatureSelf is a Step that revokes one FEP-7aa9 FeatureAuthorization the signed-in User granted, taking
// them out of that Collection, on POST.  The authorization is named by the posted "featureAuthorizationId".
type RemoveFeatureSelf struct{}

// NewRemoveFeatureSelf returns a fully initialized RemoveFeatureSelf object
func NewRemoveFeatureSelf(_ mapof.Any) (RemoveFeatureSelf, error) {
	return RemoveFeatureSelf{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step RemoveFeatureSelf) Name() string {
	return "remove-feature-self"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step RemoveFeatureSelf) RequiredModel() string {
	return ""
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step RemoveFeatureSelf) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step RemoveFeatureSelf) RequiredRoles() []string {
	return []string{}
}
