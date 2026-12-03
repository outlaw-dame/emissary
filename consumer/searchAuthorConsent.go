package consumer

import (
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SearchAuthorConsent removes a User's rows from the search index when they no longer consent to
// search (service.SearchResult.SyncAuthorConsent).  It reads the User's setting when it runs, so a
// repeat or a stale run is harmless.
func SearchAuthorConsent(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.SearchAuthorConsent"

	userID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid userId", args.GetString("userId")))
	}

	if err := factory.SearchResult().SyncAuthorConsent(session, userID); err != nil {
		return queue.Error(derp.Wrap(err, location, "Syncing search consent", userID))
	}

	return queue.Success()
}
