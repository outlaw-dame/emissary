package consumer

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// FinishQuoteRevoke completes the revocation of one quote stamp whose first attempt failed partway (see
// service.QuoteAuthorization.FinishRevoke).  Every step it repeats is safe to repeat, so any failure is
// returned as an error and the queue tries again with its backoff.
func FinishQuoteRevoke(factory *service.Factory, session data.Session, user *model.User, args mapof.Any) queue.Result {

	const location = "consumer.FinishQuoteRevoke"

	quoteAuthorizationID, err := primitive.ObjectIDFromHex(args.GetString("quoteAuthorizationId"))

	if err != nil {
		return queue.Failure(derp.BadRequest(location, "quoteAuthorizationId is required", args.GetString("quoteAuthorizationId")))
	}

	if err := factory.QuoteAuthorization().FinishRevoke(session, user.UserID, quoteAuthorizationID); err != nil {
		return queue.Error(derp.Wrap(err, location, "Finishing quote revocation", quoteAuthorizationID))
	}

	return queue.Success()
}
