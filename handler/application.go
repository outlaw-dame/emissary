package handler

import (
	"net/http"

	"github.com/EmissarySocial/emissary/handler/activitypub"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetApplicationActor generates JSON-LD for the @application actor
func GetApplicationActor(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	const location = "handler.GetApplicationActor"

	// Generate JSON-LD for this @application actor
	domainService := factory.Domain()
	result, err := domainService.GetJSONLD(session)

	if err != nil {
		return derp.Wrap(err, location, "Generating JSON-LD for domain actor")
	}

	// Return Success
	ctx.Response().Header().Set("Content-Type", vocab.ContentTypeActivityPub)
	return ctx.JSON(200, result)
}

// PostApplicationActor_Inbox receives activities addressed to the domain's @application actor.  This
// actor is the one that follows relays (see service.RelaySubscription), so its inbox takes two kinds
// of activity: a relay's Accept of our Follow, and an Announce of a post the relay delivers.  Every
// request passes the canonical receive funnel (signature, admin-tier rules, same-origin id) first.
// Anything else is accepted and ignored, as it always was.  It never fetches anything: an Announce's
// post is loaded by a task queued after this request commits.
func PostApplicationActor_Inbox(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	const location = "handler.PostApplicationActor_Inbox"

	activityService := factory.ActivityStream()

	activity, err := activitypub.ReceiveRequest(ctx.Request(), activityService.AppClient(), activityService, factory.Rule(), session, primitive.NilObjectID)

	if err != nil {
		return derp.Wrap(err, location, "Receiving ActivityPub request")
	}

	relayService := factory.RelaySubscription()

	switch activity.Type() {

	case vocab.ActivityTypeAccept:
		if err := relayService.ReceiveAccept(session, activity); err != nil {
			return derp.Wrap(err, location, "Receiving Accept", activity.ID())
		}

	case vocab.ActivityTypeAnnounce:
		if err := relayService.ReceiveAnnounce(session, activity); err != nil {
			return derp.Wrap(err, location, "Receiving Announce", activity.ID())
		}
	}

	return ctx.NoContent(http.StatusOK)
}
