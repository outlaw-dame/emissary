package build

import (
	"io"
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/formdata"
	"github.com/benpate/derp"
)

// StepFollowTags is a Step that follows or unfollows hashtags for the signed-in User.
type StepFollowTags step.FollowTags

// Get renders nothing.  Implements the Step interface.
func (s StepFollowTags) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post follows or unfollows the posted hashtags.  The User is always the signed-in User, never the
// object being built, and every value comes from the request body (never the query string, so a
// crafted link cannot add a tag): "tag" (at most service.TagFollowMaxPerRequest) for follow and
// unfollow, "interest" (at most one per model.Interests) and "consent" for interests.  A longer list
// is refused with a 422, as is a follow past service.TagFollowMaxPerUser.
func (s StepFollowTags) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepFollowTags.Post"

	// RULE: User MUST be authenticated to use this step
	if !builder.IsAuthenticated() {
		return Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	// RULE: One request follows or unfollows a bounded number of tags, and names each interest once
	if len(values["tag"]) > service.TagFollowMaxPerRequest {
		return Halt().WithError(derp.BadRequest(location, "Too many hashtags in one request", len(values["tag"]), derp.WithCode(http.StatusUnprocessableEntity)))
	}

	if len(values["interest"]) > len(model.Interests()) {
		return Halt().WithError(derp.BadRequest(location, "Too many interests in one request", len(values["interest"]), derp.WithCode(http.StatusUnprocessableEntity)))
	}

	userID := builder.AuthenticatedID()
	session := builder.session()
	tagFollowService := builder.factory().TagFollow()

	switch s.Action {

	case step.FollowTagsActionInterests:

		// RULE: Interests are followed only with the User's explicit consent
		if values.Get("consent") != "true" {
			return Continue()
		}

		if _, err := tagFollowService.FollowInterests(session, userID, values["interest"]...); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Following interests"))
		}

	case step.FollowTagsActionUnfollow:

		for _, tag := range values["tag"] {
			if _, err := tagFollowService.Unfollow(session, userID, tag); err != nil {
				return Halt().WithError(derp.Wrap(err, location, "Unfollowing hashtag", tag))
			}
		}

	default:

		for _, tag := range values["tag"] {
			if _, err := tagFollowService.Follow(session, userID, tag); err != nil {
				return Halt().WithError(derp.Wrap(err, location, "Following hashtag", tag))
			}
		}
	}

	return Continue()
}
