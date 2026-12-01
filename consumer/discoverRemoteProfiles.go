package consumer

import (
	"context"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
)

// DiscoverRemoteProfiles runs one discovery source for one Domain and queues a RefreshRemoteProfile task for
// each account it suggests (see service.RemoteProfile.Discover).  It is scheduled daily, once per source.
//
// It runs through WithFactory with a plain session, deliberately NOT a transaction: it reads directories on
// other servers, which can take minutes, and it writes nothing itself.  The tasks it queues are published at
// once, because there is no transaction to wait for.
func DiscoverRemoteProfiles(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.DiscoverRemoteProfiles"

	source := args.GetString("source")

	if source == "" {
		return queue.Failure(derp.BadRequest(location, "source is required"))
	}

	// A plain session, deliberately NOT a transaction
	session, err := factory.Server().Session(context.Background())

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening database session"))
	}

	defer session.Close()

	count, err := factory.RemoteProfile().Discover(session, source)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Running discovery source", source))
	}

	log.Debug().Str("location", location).Str("source", source).Int("queued", count).Msg("Discovery source queued accounts")

	return queue.Success()
}
