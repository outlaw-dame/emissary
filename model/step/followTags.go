package step

import (
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
)

// FollowTagsActionFollow follows every posted "tag" value
const FollowTagsActionFollow = "follow"

// FollowTagsActionUnfollow unfollows every posted "tag" value
const FollowTagsActionUnfollow = "unfollow"

// FollowTagsActionInterests follows the hashtags of every posted "interest", only with "consent=true"
const FollowTagsActionInterests = "interests"

// FollowTags is a Step that follows or unfollows hashtags for the signed-in User, on POST.  Its
// "interests" action is onboarding: it follows model.InterestHashtags for the chosen interests, and
// only when the User consented.
type FollowTags struct {
	Action string
}

// NewFollowTags returns a fully initialized FollowTags object
func NewFollowTags(stepInfo mapof.Any) (FollowTags, error) {

	const location = "model.step.NewFollowTags"

	action := stepInfo.GetString("action")

	if action == "" {
		action = FollowTagsActionFollow
	}

	switch action {
	case FollowTagsActionFollow, FollowTagsActionUnfollow, FollowTagsActionInterests:
		return FollowTags{Action: action}, nil
	}

	return FollowTags{}, derp.Internal(location, "Invalid 'action' (follow, unfollow, or interests)", action)
}

// Name returns the name of the step, which is used in debugging.
func (step FollowTags) Name() string {
	return "follow-tags"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step FollowTags) RequiredModel() string {
	return ""
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step FollowTags) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step FollowTags) RequiredRoles() []string {
	return []string{}
}
