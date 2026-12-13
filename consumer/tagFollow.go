package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// tagBackfillTimeout bounds one backfill, which asks several servers and loads up to a dozen posts
const tagBackfillTimeout = 2 * time.Minute

// RelaySubscriptionSync makes one relay subscription match its demand (service.RelaySubscription.Sync).
// It counts demand when it runs, so a repeat is harmless; its signature collapses repeats that wait.
func RelaySubscriptionSync(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.RelaySubscriptionSync"

	kind := args.GetString("kind")
	value := args.GetString("value")

	if (kind == "") || (value == "") {
		return queue.Failure(derp.BadRequest(location, "kind and value are required", kind, value))
	}

	return relayResult(location, factory.RelaySubscription().Sync(session, kind, value), value)
}

// RelaySubscriptionSweep re-sends unaccepted relay Follows, Undoes subscriptions nobody wants, queues
// a sync for any followed tag with no subscription, and ages out the NewsItems that only a followed
// tag or a saved Collection brought.  It rides the hourly batch, every four hours.
func RelaySubscriptionSweep(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.RelaySubscriptionSweep"

	if err := factory.RelaySubscription().Sweep(session); err != nil {
		return queue.Error(derp.Wrap(err, location, "Sweeping relay subscriptions"))
	}

	if _, err := factory.TagFollow().PurgeIndirectItems(session, time.Now()); err != nil {
		return queue.Error(derp.Wrap(err, location, "Purging indirect items"))
	}

	return queue.Success()
}

// TagFollowFanOut loads one post and offers it to every local User who follows one of its hashtags.
// The relay inbox and the followed-source pipeline queue it post-commit, so neither waits on another
// server; its signature collapses the same post arriving several ways at once.  The post is loaded by
// the @application actor's client, through the cache and the admin-tier rules.
func TagFollowFanOut(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.TagFollowFanOut"

	url := args.GetString("url")

	if url == "" {
		return queue.Failure(derp.BadRequest(location, "url is required"))
	}

	document, err := factory.ActivityStream().AppClient().Load(url)

	if err != nil {

		// A host that is throttling us asks for a later try
		if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
			return queue.Requeue(delay)
		}

		// A post that is gone, or that a rule refuses, fails the same way every time.  That is a
		// known outcome, so it ends the task successfully rather than reporting it on every delivery.
		if derp.IsClientError(err) {
			log.Debug().Str("location", location).Str("url", url).Err(err).Msg("Dropping a tagged post that cannot be loaded")
			return queue.Success()
		}

		return queue.Error(derp.Wrap(err, location, "Loading post", url))
	}

	if _, err := factory.TagFollow().FanOut(session, document, service.TagFanOutMaxAge(), primitive.NilObjectID); err != nil {
		return queue.Error(derp.Wrap(err, location, "Fanning out post", url))
	}

	return queue.Success()
}

// TagFollowBackfill fills a newly followed hashtag with recent public posts for one User.  It runs
// through WithFactory and its own plain session, deliberately not WithSession: it asks several
// servers and loads a dozen posts, which can outlast MongoDB's 60-second transaction limit.  Each
// NewsItem it saves is idempotent, so a retry adds nothing twice.  A backfill past the domain's quota
// is requeued for the next window (see service.TagFollow.Backfill for the limits).
func TagFollowBackfill(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.TagFollowBackfill"

	userID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid userId"))
	}

	value := args.GetString("value")

	if value == "" {
		return queue.Failure(derp.BadRequest(location, "value is required"))
	}

	session, cancel, err := factory.Session(tagBackfillTimeout)

	if err != nil {
		return queue.Error(derp.Wrap(err, location, "Opening session"))
	}

	defer cancel()

	if _, err := factory.TagFollow().Backfill(session, userID, value); err != nil {

		// The domain has started its quota of backfills; this one waits for the next window
		if isTooMany, _ := derp.IsTooManyRequests(err); isTooMany {
			return queue.Requeue(service.TagBackfillBusyDelay())
		}

		return queue.Error(derp.Wrap(err, location, "Backfilling hashtag", value))
	}

	return queue.Success()
}

// relayResult classifies a relay sync error: a relay that throttles is retried later, and one that
// refuses (a 4xx, which retrying can never fix) ends the task successfully after a debug log, so the
// same refusal is not reported on every sync.  The next follower or sweep tries again.
func relayResult(location string, err error, value string) queue.Result {

	if err == nil {
		return queue.Success()
	}

	if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {
		return queue.Requeue(delay)
	}

	if derp.IsClientError(err) {
		log.Debug().Str("location", location).Str("value", value).Err(err).Msg("Relay refused the subscription")
		return queue.Success()
	}

	return queue.Error(derp.Wrap(err, location, "Syncing relay subscription", value))
}
