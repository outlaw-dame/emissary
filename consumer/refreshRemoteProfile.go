package consumer

import (
	"context"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// RefreshRemoteProfile reads an actor a source suggested, and records its consent, refusals, featured
// hashtags, and pinned posts.  Sources only suggest; this task, reading the actor's own document, decides.
//
// It runs through WithFactory with a plain session, deliberately NOT a transaction: it fetches the actor and
// up to four collection pages from another server, which can outlast MongoDB's transaction limit, and a
// retried transaction would fetch them all again.  Its writes are single atomic updates that need none.
func RefreshRemoteProfile(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.RefreshRemoteProfile"

	actorID := args.GetString("actorId")

	if actorID == "" {
		return queue.Failure(derp.BadRequest(location, "actorId is required"))
	}

	// A plain session, deliberately NOT a transaction
	session, err := factory.Server().Session(context.Background())

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening database session"))
	}

	defer session.Close()

	actor, err := factory.ActivityStream().AppClient().Load(actorID)

	if err != nil {

		// RULE: 429 first, because derp.IsClientError covers it too.  The host is throttling, not refusing.
		if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
			return queue.Requeue(delay)
		}

		// Gone (404, 410) or now refusing (401, 403): an account stored earlier must stop being recommended,
		// and nothing will change by retrying
		if derp.IsClientError(err) {

			log.Debug().Str("location", location).Str("actor", actorID).Err(err).Msg("Marking an actor that cannot be read")

			if err := factory.RemoteProfile().MarkUnavailable(session, actorID, derp.ErrorCode(err)); err != nil {
				return queue.Error(derp.Wrap(err, location, "Marking profile unavailable", actorID))
			}

			return queue.Success()
		}

		return queue.Error(derp.Wrap(err, location, "Loading actor", actorID))
	}

	source := model.RemoteProfileSource{
		Name:   args.GetString("source"),
		Reason: args.GetString("reason"),
		Rank:   args.GetInt("rank"),
	}

	var sourcePointer *model.RemoteProfileSource

	if source.Name != "" {
		source.Date = time.Now().Unix()
		sourcePointer = &source
	}

	if _, err := factory.RemoteProfile().RefreshFromActor(session, actor, sourcePointer); err != nil {
		return queue.Error(derp.Wrap(err, location, "Saving profile", actorID))
	}

	return queue.Success()
}
