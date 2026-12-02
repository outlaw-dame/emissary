package consumer

import (
	"context"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// VerifyFeatureAuthorization dereferences the FeatureAuthorization that a remote account's Accept names (FEP-7aa9),
// verifies it, and records it on the Recommends row that asked.  The inbox queues it post-commit, because an inbox
// handler never fetches from another server.
//
// It runs through WithFactory with a plain session, NOT a transaction, as RefreshRemoteProfile does: it fetches a
// document from another server, and its one write is a conditional update that needs none.
func VerifyFeatureAuthorization(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.VerifyFeatureAuthorization"

	ownerID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return queue.Failure(derp.BadRequest(location, "userId is required"))
	}

	requestID := args.GetString("requestId")
	actorID := args.GetString("actorId")
	authorizationURL := args.GetString("authorizationUrl")

	if (requestID == "") || (actorID == "") || (authorizationURL == "") {
		return queue.Failure(derp.BadRequest(location, "requestId, actorId, and authorizationUrl are required"))
	}

	session, err := factory.Server().Session(context.Background())

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening database session"))
	}

	defer session.Close()

	err = factory.Recommendation().VerifyFeatureAuthorization(session, ownerID, requestID, actorID, authorizationURL)

	if err == nil {
		return queue.Success()
	}

	// RULE: 429 first, because derp.IsClientError covers it too.  The host is throttling, not refusing.
	if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
		return queue.Requeue(delay)
	}

	// RULE: An authorization that does not verify is refused for good, and reported once
	if derp.IsForbidden(err) {
		derp.Report(err)
		return queue.Success()
	}

	// RULE: An authorization that cannot be read (gone, refused) or whose row is gone changes nothing, and
	// retrying will not help
	if derp.IsClientError(err) {
		log.Debug().Str("location", location).Str("authorization", authorizationURL).Err(err).Msg("Dropping a FeatureAuthorization that cannot be verified")
		return queue.Success()
	}

	return queue.Error(derp.Wrap(err, location, "Verifying FeatureAuthorization", authorizationURL))
}
