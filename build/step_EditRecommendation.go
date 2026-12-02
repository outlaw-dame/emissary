package build

import (
	"io"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/formdata"
	"github.com/benpate/derp"
	"github.com/benpate/uri"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// StepEditRecommendation is a Step that changes the signed-in User's own Recommends list.
type StepEditRecommendation step.EditRecommendation

// Get renders nothing.  Implements the Step interface.
func (s StepEditRecommendation) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post adds, updates, deletes, or sorts rows of the signed-in User's own list.  The list is always the
// signed-in User's, never the object being built, so no request can change anyone else's, and every value
// comes from the request body (never the query string, so a crafted link cannot add an account).
func (s StepEditRecommendation) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepEditRecommendation.Post"

	// RULE: A list belongs to a signed-in User
	if !builder.IsAuthenticated() {
		return Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	factory := builder.factory()
	session := builder.session()
	ownerID := builder.AuthenticatedID()
	recommendationService := factory.Recommendation()

	switch s.Action {

	case step.EditRecommendationActionUpdate:

		recommendationID, err := primitive.ObjectIDFromHex(values.Get("recommendationId"))

		if err != nil {
			return Halt().WithError(derp.BadRequest(location, "Invalid recommendationId"))
		}

		if err := recommendationService.Update(session, ownerID, recommendationID, values.Get("note")); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Updating Recommendation"))
		}

	case step.EditRecommendationActionDelete:

		recommendationID, err := primitive.ObjectIDFromHex(values.Get("recommendationId"))

		if err != nil {
			return Halt().WithError(derp.BadRequest(location, "Invalid recommendationId"))
		}

		if err := recommendationService.Delete(session, ownerID, recommendationID); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Deleting Recommendation"))
		}

	case step.EditRecommendationActionSort:

		posted := values["recommendationId"]

		// RULE: A sort names at most the whole list
		if len(posted) > 2*service.RecommendationMaxPerOwner {
			return Halt().WithError(derp.BadRequest(location, "Too many rows in one request"))
		}

		recommendationIDs := make([]primitive.ObjectID, 0, len(posted))

		for _, value := range posted {
			if recommendationID, err := primitive.ObjectIDFromHex(value); err == nil {
				recommendationIDs = append(recommendationIDs, recommendationID)
			}
		}

		if err := recommendationService.Sort(session, ownerID, recommendationIDs); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Sorting Recommendations"))
		}

	default:

		owner := model.NewUser()

		if err := factory.User().LoadByID(session, ownerID, &owner); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Loading signed-in User"))
		}

		actorID, err := resolveRecommendedActor(builder, values.Get("actorId"))

		if err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Finding the account to recommend"))
		}

		if _, err := recommendationService.Add(session, &owner, actorID, values.Get("note")); err != nil {
			return Halt().WithError(derp.Wrap(err, location, "Adding Recommendation"))
		}
	}

	// The list drawn after this step must be read again, not taken from earlier in the request
	if changer, ok := builder.(recommendationListChanger); ok {
		changer.forgetRecommendations()
	}

	return Continue()
}

// resolveRecommendedActor returns the actor ID for what a person typed: a URL on this server is returned as
// it is (the Recommendation service finds the User), and anything else, a remote URL or a handle such as
// @writer@example.com, is loaded through the application's ActivityStream client, which follows WebFinger
// and the SSRF policy, and must be an actor.  The actor's own `id` is what is stored.
func resolveRecommendedActor(builder Builder, value string) (string, error) {

	const location = "build.resolveRecommendedActor"

	value = strings.TrimSpace(value)

	if (value == "") || (len(value) > 2048) {
		return "", derp.BadRequest(location, "Enter the address or handle of an account")
	}

	factory := builder.factory()

	if strings.HasPrefix(value, "http://") || strings.HasPrefix(value, "https://") {
		if strings.EqualFold(uri.Hostname(value), uri.Hostname(factory.Host())) {
			return value, nil
		}
	}

	actor, err := factory.ActivityStream().GetActor(value)

	if err != nil {
		return "", derp.Wrap(err, location, "Loading actor", derp.WithNotFound())
	}

	return actor.ID(), nil
}

// StepRemoveRecommendationSelf is a Step that takes the signed-in User off another publication's list.
type StepRemoveRecommendationSelf step.RemoveRecommendationSelf

// Get renders nothing.  Implements the Step interface.
func (s StepRemoveRecommendationSelf) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post removes the signed-in User from the list of the publication named by the posted "ownerId".  The row is
// kept, marked removed, so the owner still sees it and cannot add the User again.  Read from the body only.
func (s StepRemoveRecommendationSelf) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepRemoveRecommendationSelf.Post"

	// RULE: Only a signed-in User removes themself
	if !builder.IsAuthenticated() {
		return Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	ownerID, err := primitive.ObjectIDFromHex(values.Get("ownerId"))

	if err != nil {
		return Halt().WithError(derp.BadRequest(location, "Invalid ownerId"))
	}

	factory := builder.factory()
	session := builder.session()
	user := model.NewUser()

	if err := factory.User().LoadByID(session, builder.AuthenticatedID(), &user); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Loading signed-in User"))
	}

	if err := factory.Recommendation().RemoveSelf(session, &user, ownerID); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Removing self from Recommends list"))
	}

	return Continue()
}

// StepRemoveFeatureSelf is a Step that revokes one FEP-7aa9 FeatureAuthorization the signed-in User granted.
type StepRemoveFeatureSelf step.RemoveFeatureSelf

// Get renders nothing.  Implements the Step interface.
func (s StepRemoveFeatureSelf) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post revokes the signed-in User's FeatureAuthorization named by the posted "featureAuthorizationId": a remote
// Collection's owner is sent a Delete of it, and a Recommends list on this server takes the User off, as
// remove-recommendation-self does.  It acts only on the signed-in User's own authorizations, and reads the body only.
func (s StepRemoveFeatureSelf) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepRemoveFeatureSelf.Post"

	// RULE: Only a signed-in User revokes their own consent
	if !builder.IsAuthenticated() {
		return Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	featureAuthorizationID, err := primitive.ObjectIDFromHex(values.Get("featureAuthorizationId"))

	if err != nil {
		return Halt().WithError(derp.BadRequest(location, "Invalid featureAuthorizationId"))
	}

	factory := builder.factory()
	session := builder.session()
	user := model.NewUser()

	if err := factory.User().LoadByID(session, builder.AuthenticatedID(), &user); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Loading signed-in User"))
	}

	if err := factory.FeatureAuthorization().RemoveSelf(session, &user, featureAuthorizationID); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Removing self from Collection"))
	}

	return Continue()
}
