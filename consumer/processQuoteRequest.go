package consumer

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// ProcessQuoteRequest answers a FEP-044f QuoteRequest that a local author's inbox accepted: it loads the quote
// post from its origin, decides with the author's policy and rules, and sends an Accept with a stamp, or a
// Reject (see service.QuoteAuthorization.ProcessRequest).  The inbox queues it post-commit, so the sender's
// request never waits on another server.  It runs inside WithUser's transaction, as ProcessInboxReaction does:
// its writes (the stamp, the count, the notification) commit together, and its answer is queued after them.
func ProcessQuoteRequest(factory *service.Factory, session data.Session, user *model.User, args mapof.Any) queue.Result {

	const location = "consumer.ProcessQuoteRequest"

	request := service.QuoteRequest{
		ID:            args.GetString("requestId"),
		QuoterActorID: args.GetString("actorId"),
		ObjectID:      args.GetString("objectId"),
		InstrumentID:  args.GetString("instrumentId"),
	}

	if (request.ID == "") || (request.QuoterActorID == "") || (request.ObjectID == "") || (request.InstrumentID == "") {
		return queue.Failure(derp.BadRequest(location, "requestId, actorId, objectId, and instrumentId are required", request.ID))
	}

	err := factory.QuoteAuthorization().ProcessRequest(session, user, request)

	if err == nil {
		return queue.Success()
	}

	// RULE: 429 first, because derp.IsClientError covers it too.  The host is throttling, not refusing.
	if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
		return queue.Requeue(delay)
	}

	// RULE: A request that names nothing answerable fails the same way every time, and retrying will not help
	if derp.IsClientError(err) {
		log.Debug().Str("location", location).Str("request", request.ID).Err(err).Msg("Dropping a QuoteRequest that cannot be answered")
		return queue.Success()
	}

	return queue.Error(derp.Wrap(err, location, "Answering QuoteRequest", request.ID))
}
