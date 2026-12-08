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

// AppendConversationLog adds one entry to a User's ConversationLog, the durable stream that
// /@me/streams/conversations serves.  The Notification and Object services publish it post-commit whenever
// the User's direct messages change.  The append is one atomic update, safe on any server, and every
// server's change watcher wakes its own readers.
func AppendConversationLog(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	const location = "consumer.AppendConversationLog"

	log.Trace().Msg("Task: AppendConversationLog")

	userID, err := primitive.ObjectIDFromHex(args.GetString("userId"))

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Invalid 'userId' argument", args.GetString("userId")))
	}

	if _, err := queries.AppendConversationLog(session.Context(), session, userID, time.Now().UnixMilli()); err != nil {
		return queue.Error(derp.Wrap(err, location, "Appending to conversation log", userID))
	}

	return queue.Success()
}
