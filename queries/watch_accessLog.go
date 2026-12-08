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
	watchLog(ctx, server, AccessLogCollection, result, realtime.NewMessage_AccessLog)
}

// watchLog is the watcher every per-owner log shares: each change to a document in `collection` sends
// `message(owner)` for the owner whose _id changed.
func watchLog(ctx context.Context, server data.Server, collection string, result chan<- realtime.Message, message func(primitive.ObjectID) realtime.Message) {

	const location = "queries.watchLog"

	watcher := changeWatcher{
		collection: collection,
		onKey: func(ctx context.Context, key bson.Raw) {

			var document struct {
				OwnerID primitive.ObjectID `bson:"_id"`
			}

			if err := bson.Unmarshal(key, &document); err != nil {
				derp.Report(derp.Wrap(err, location, "Decoding log key from change event", collection))
				return
			}

			if document.OwnerID.IsZero() {
				return
			}

			sendMessage(ctx, result, message(document.OwnerID))
		},
	}

	watcher.run(ctx, server)
}
