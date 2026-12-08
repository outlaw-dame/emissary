package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/realtime"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// WatchConversationLog wakes this server's durable conversation streams whenever any server appends to a User's
// ConversationLog, until ctx is canceled.  Like WatchNotificationLog, it reads each event's documentKey: the log's
// _id is the User's ID.  A change event describes a committed write, so a woken reader finds it.
func WatchConversationLog(ctx context.Context, server data.Server, result chan<- realtime.Message) {

	const location = "queries.WatchConversationLog"

	watcher := changeWatcher{
		collection: ConversationLogCollection,
		onKey: func(ctx context.Context, key bson.Raw) {

			var document struct {
				UserID primitive.ObjectID `bson:"_id"`
			}

			if err := bson.Unmarshal(key, &document); err != nil {
				derp.Report(derp.Wrap(err, location, "Decoding ConversationLog key from change event"))
				return
			}

			if document.UserID.IsZero() {
				return
			}

			sendMessage(ctx, result, realtime.NewMessage_ConversationLog(document.UserID))
		},
	}

	watcher.run(ctx, server)
}
