package step

import (
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
)

// EditRecommendationActionAdd adds the posted "actorId" (with an optional "note") to the signed-in User's list
const EditRecommendationActionAdd = "add"

// EditRecommendationActionUpdate changes the "note" on the posted "recommendationId"
const EditRecommendationActionUpdate = "update"

// EditRecommendationActionDelete takes the posted "recommendationId" off the list
const EditRecommendationActionDelete = "delete"

// EditRecommendationActionSort puts the list in the order of the posted "recommendationId" values
const EditRecommendationActionSort = "sort"

// EditRecommendation is a Step that changes the signed-in User's own Recommends list, on POST
type EditRecommendation struct {
	Action string
}

// NewEditRecommendation returns a fully initialized EditRecommendation object
func NewEditRecommendation(stepInfo mapof.Any) (EditRecommendation, error) {

	const location = "model.step.NewEditRecommendation"

	action := first(stepInfo.GetString("action"), EditRecommendationActionAdd)

	switch action {
	case EditRecommendationActionAdd, EditRecommendationActionUpdate, EditRecommendationActionDelete, EditRecommendationActionSort:
		return EditRecommendation{Action: action}, nil
	}

	return EditRecommendation{}, derp.Internal(location, "Invalid 'action' (add, update, delete, or sort)", action)
}

// Name returns the name of the step, which is used in debugging.
func (step EditRecommendation) Name() string {
	return "edit-recommendation"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step EditRecommendation) RequiredModel() string {
	return ""
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step EditRecommendation) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step EditRecommendation) RequiredRoles() []string {
	return []string{}
}

// RemoveRecommendationSelf is a Step that takes the signed-in User off another publication's Recommends
// list, on POST.  The list is named by the posted "ownerId".
type RemoveRecommendationSelf struct{}

// NewRemoveRecommendationSelf returns a fully initialized RemoveRecommendationSelf object
func NewRemoveRecommendationSelf(_ mapof.Any) (RemoveRecommendationSelf, error) {
	return RemoveRecommendationSelf{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step RemoveRecommendationSelf) Name() string {
	return "remove-recommendation-self"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step RemoveRecommendationSelf) RequiredModel() string {
	return ""
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step RemoveRecommendationSelf) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step RemoveRecommendationSelf) RequiredRoles() []string {
	return []string{}
}
