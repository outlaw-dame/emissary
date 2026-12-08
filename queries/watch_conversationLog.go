package queries

import (
	"context"

	"github.com/EmissarySocial/emissary/realtime"
	"github.com/benpate/data"
)

// WatchConversationLog wakes this server's durable conversation streams whenever any server appends to a User's
// ConversationLog, until ctx is canceled.  The log's _id is the User's ID.
func WatchConversationLog(ctx context.Context, server data.Server, result chan<- realtime.Message) {
	watchLog(ctx, server, ConversationLogCollection, result, realtime.NewMessage_ConversationLog)
}
