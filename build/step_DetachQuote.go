package build

import (
	"io"

	"github.com/EmissarySocial/emissary/model/step"
	"github.com/EmissarySocial/emissary/tools/formdata"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// StepDetachQuote is a Step that revokes one FEP-044f QuoteAuthorization the signed-in User granted.
type StepDetachQuote step.DetachQuote

// Get renders nothing.  Implements the Step interface.
func (s StepDetachQuote) Get(builder Builder, _ io.Writer) PipelineBehavior {
	return nil
}

// Post revokes the signed-in User's QuoteAuthorization named by the posted "quoteAuthorizationId": the quote
// post's server is sent a Delete of the stamp, and the quote stops counting on the post.  It acts only on the
// signed-in User's own stamps, whatever object the action is built on, and reads the body only, so a crafted
// link changes nothing.
func (s StepDetachQuote) Post(builder Builder, _ io.Writer) PipelineBehavior {

	const location = "build.StepDetachQuote.Post"

	// RULE: Only a signed-in User detaches their own post
	if !builder.IsAuthenticated() {
		return Halt().WithError(derp.Unauthorized(location, "Anonymous user is not authorized to perform this action"))
	}

	values, err := formdata.ParseBody(builder.request())

	if err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Parsing form values"))
	}

	quoteAuthorizationID, err := primitive.ObjectIDFromHex(values.Get("quoteAuthorizationId"))

	if err != nil {
		return Halt().WithError(derp.BadRequest(location, "Invalid quoteAuthorizationId"))
	}

	if err := builder.factory().QuoteAuthorization().Detach(builder.session(), builder.AuthenticatedID(), quoteAuthorizationID); err != nil {
		return Halt().WithError(derp.Wrap(err, location, "Detaching quote"))
	}

	return Continue()
}
