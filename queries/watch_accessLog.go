package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/realtime"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// WatchAccessLog wakes this server's durable access streams whenever any server appends to an Identity's
// AccessLog, until ctx is canceled.  Like WatchNotificationLog, it reads each event's documentKey: the log's
// _id is the Identity's ID.  A change event describes a committed write, so a woken reader finds it.
func WatchAccessLog(ctx context.Context, server data.Server, result chan<- realtime.Message) {

	const location = "queries.WatchAccessLog"

	watcher := changeWatcher{
		collection: AccessLogCollection,
		onKey: func(ctx context.Context, key bson.Raw) {

			var document struct {
				IdentityID primitive.ObjectID `bson:"_id"`
			}

			if err := bson.Unmarshal(key, &document); err != nil {
				derp.Report(derp.Wrap(err, location, "Decoding AccessLog key from change event"))
				return
			}

			if document.IdentityID.IsZero() {
				return
			}

			sendMessage(ctx, result, realtime.NewMessage_AccessLog(document.IdentityID))
		},
	}

	watcher.run(ctx, server)
}
