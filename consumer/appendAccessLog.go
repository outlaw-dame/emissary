package consumer

import (
	"time"

	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// AppendAccessLog adds one entry to an Identity's AccessLog, the durable stream that /@guest/streams/access
// serves.  Identity.RefreshPrivileges publishes it post-commit, only when the Identity's access changed.  The
// append is one atomic update, safe on any server, and every server's change watcher wakes its own readers.
func AppendAccessLog(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.AppendAccessLog"

	log.Trace().Msg("Task: AppendAccessLog")

	identityID, err := primitive.ObjectIDFromHex(args.GetString("identityId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid 'identityId' argument", args.GetString("identityId")))
	}

	if _, err := queries.AppendAccessLog(session.Context(), session, identityID, time.Now().UnixMilli()); err != nil {
		return queue.Error(derp.Wrap(err, location, "Appending to access log", identityID))
	}

	return queue.Success()
}
