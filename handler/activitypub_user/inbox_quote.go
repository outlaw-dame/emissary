package activitypub_user

import (
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/headers"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// inbox_QuoteRequest answers a FEP-044f QuoteRequest delivered to this User's inbox.  It returns TRUE when the
// activity was one, and is then done with it.
//
// It is handled here, and not through the hannibal router, for the reason inbox_FeatureConsent gives: the router
// and inbox_SaveActivity both load a bare-string object to learn its type, and a QuoteRequest names its object
// (this User's post) and often its instrument (the quote post) by URL.  Nothing here loads anything, from the
// network or the database: the request is read for its ids, bound to the signing actor's origin, and handed to
// the ProcessQuoteRequest task post-commit, which loads the quote post, decides, and answers.  The request is a
// protocol message, so it is not kept in the inbox.
//
// It has already passed the receive funnel: the signature is verified, the sender's rules are applied (a sender
// the User blocked was refused there), and the activity's id is on the signing actor's origin.
func inbox_QuoteRequest(context Context, activity streams.Document) (bool, error) {

	if !service.IsQuoteRequest(activity) {
		return false, nil
	}

	if err := context.factory.QuoteAuthorization().ReceiveRequest(context.session, context.user, activity); err != nil {
		return true, derp.Wrap(err, "handler.activitypub_user.inbox_QuoteRequest", "Receiving QuoteRequest")
	}

	return true, nil
}

// GetQuoteAuthorization serves one FEP-044f QuoteAuthorization an author granted, so that any server can verify
// the author's consent to a quote of their post.  A revoked stamp is gone (404), and so is every stamp while the
// author no longer consents.  The stamp names the quote and the quoted post by id only, so it is the same for
// every viewer.
func GetQuoteAuthorization(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.activitypub_user.GetQuoteAuthorization"

	// RULE: Only public users publish quotable posts
	if !user.IsPublic {
		return derp.NotFound(location, "QuoteAuthorization not found")
	}

	quoteAuthorizationID, err := primitive.ObjectIDFromHex(ctx.Param("authorizationId"))

	if err != nil {
		return derp.NotFound(location, "QuoteAuthorization not found")
	}

	authorization := model.NewQuoteAuthorization()

	if err := factory.QuoteAuthorization().LoadLive(session, user.UserID, quoteAuthorizationID, &authorization); err != nil {
		return derp.Wrap(err, location, "Loading QuoteAuthorization", quoteAuthorizationID)
	}

	// RULE: A stamp is served only while the author still consents.  A revocation that raced a QuoteRequest on
	// another server can leave a live row behind; this check, against the Stream as loaded for this request,
	// keeps it from ever verifying.
	if !factory.QuoteAuthorization().IsServable(session, &authorization) {
		return derp.NotFound(location, "QuoteAuthorization not found")
	}

	headers.SetVariant(ctx.Response().Header(), headers.VariantActivityPub)
	return ctx.JSON(http.StatusOK, authorization.JSONLD(user.ActivityPubURL()))
}
