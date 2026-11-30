package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/realtime"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// WatchNotificationLog wakes this server's durable notification streams whenever any server appends to a
// User's NotificationLog, until ctx is canceled.  Appends are `$set`/`$push` updates, which carry no document
// without UpdateLookup, so it reads the event's documentKey: the log's _id is the User's ID.
//
// It feeds the broker's update channel like the other watchers.  A change event describes a write that has
// already been committed, so the "mid-transaction" hazard of channel sends (realtime/AGENTS.md) does not apply.
func WatchNotificationLog(ctx context.Context, server data.Server, result chan<- realtime.Message) {

	const location = "queries.WatchNotificationLog"

	watcher := changeWatcher{
		collection: NotificationLogCollection,
		onKey: func(ctx context.Context, key bson.Raw) {

			var document struct {
				UserID primitive.ObjectID `bson:"_id"`
			}

			if err := bson.Unmarshal(key, &document); err != nil {
				derp.Report(derp.Wrap(err, location, "Decoding NotificationLog key from change event"))
				return
			}

			if document.UserID.IsZero() {
				return
			}

			sendMessage(ctx, result, realtime.NewMessage_NotificationLog(document.UserID))
		},
	}

	watcher.run(ctx, server)
}
