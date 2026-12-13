package consumer

import (
	"context"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RecommendationFollowMove replaces an account that moved with its new address on every Recommends list that
// names it.  The task is told only which account moved; it reads that account and the one it names itself, and
// acts only when each vouches for the other (see service.VerifyMove).
//
// It runs through WithFactory with a plain session, deliberately NOT a transaction: it reads two actors from
// other servers, and each list's change is a few single writes that are safe to run again.
//
// Retries are the queue's own.  A server that is down, slow, or failing is an error, which the queue tries
// again on its backoff.  A throttled one is asked to wait as long as it said.  A move that is not real, or an
// account that is gone or refuses to be read, will not change by waiting, so it is a failure.  The one refusal
// that can heal, a new account that has not yet listed the old one, is retried by the service on a bounded,
// backed-off schedule (see service.Recommendation.FollowMoveRun).
func RecommendationFollowMove(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.RecommendationFollowMove"

	actorID := args.GetString("actorId")

	if actorID == "" {
		return queue.Failure(derp.BadRequest(location, "actorId is required"))
	}

	after := primitive.NilObjectID

	if value := args.GetString("after"); value != "" {

		parsed, err := primitive.ObjectIDFromHex(value)

		if err != nil {
			return queue.Failure(derp.BadRequest(location, "after must be a row id", value))
		}

		after = parsed
	}

	// A negative or missing count is a first run; one past the limit is refused by the service, so a bad value cannot extend the retries
	attempt := max(args.GetInt("attempt"), 0)

	session, err := factory.Server().Session(context.Background())

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening database session"))
	}

	defer session.Close()

	return followMoveResult(factory.Recommendation().FollowMoveRun(session, actorID, after, attempt), actorID)
}

// followMoveResult says what the queue should do with the outcome of one run
func followMoveResult(err error, actorID string) queue.Result {

	const location = "consumer.RecommendationFollowMove"

	if err == nil {
		return queue.Success()
	}

	// RULE: 429 first, because derp.IsClientError covers it too.  The host is throttling, not refusing.
	if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
		return queue.Requeue(delay)
	}

	if derp.IsClientError(err) {
		return queue.Failure(derp.Wrap(err, location, "Move not followed", actorID))
	}

	return queue.Error(derp.Wrap(err, location, "Following move", actorID))
}
