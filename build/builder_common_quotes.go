package build

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
)

// OwnerQuotePolicy returns the quote policy the signed-in User has set as their account default:
// "everyone", "followers", or "nobody".  An "Edit Artifact" form uses it to label its "Your default"
// choice with the value that choice really means (model.User.QuotePolicy, as read by
// model.ChosenQuotePolicy, the same rule a new Stream is stamped with).
//
// It reads only the User this builder is acting for (the signed-in User, or the User a Domain Owner is
// masquerading as), taken from the request's authorization.  It accepts no User ID, so a template cannot
// ask for anyone else's setting.  It returns "" for a visitor who is not signed in (including a guest
// Identity), or when the User cannot be loaded, so a form never shows a default that was not read.
func (w Common) OwnerQuotePolicy() string {

	const location = "build.Common.OwnerQuotePolicy"

	userID := w._authorization.UserID

	if !w._authorization.IsAuthenticated() {
		return ""
	}

	// Reuse the User this builder already loaded, but only if it is the signed-in one
	if (w._user != nil) && (w._user.UserID == userID) {
		return model.ChosenQuotePolicy(w._user.QuotePolicy)
	}

	user := model.NewUser()

	if err := w._factory.User().LoadByID(w._session, userID, &user); err != nil {

		if !derp.IsNotFound(err) {
			derp.Report(derp.Wrap(err, location, "Loading the signed-in User", userID))
		}

		return ""
	}

	return model.ChosenQuotePolicy(user.QuotePolicy)
}
