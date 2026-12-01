package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// RefreshRemoteProfile reads an actor a source suggested, and records its consent, refusals, featured
// hashtags, and pinned posts.  Sources only suggest; this task, reading the actor's own document, decides.
func RefreshRemoteProfile(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.RefreshRemoteProfile"

	actorID := args.GetString("actorId")

	if actorID == "" {
		return queue.Failure(derp.BadRequest(location, "actorId is required"))
	}

	actor, err := factory.ActivityStream().AppClient().Load(actorID)

	if err != nil {

		if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
			return queue.Requeue(delay)
		}

		// Gone, refused, or not an actor: nothing to recommend, and nothing will change by retrying
		if derp.IsClientError(err) {
			log.Debug().Str("location", location).Str("actor", actorID).Err(err).Msg("Skipping an actor that cannot be read")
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
