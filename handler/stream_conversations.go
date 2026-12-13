package handler

import (
	"context"
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/durablestream"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetConversationStream serves the signed-in User's ConversationLog as a Durable Stream (tools/durablestream).
// Each message means "your direct messages changed", so an open conversation view refreshes when one arrives,
// is sent, is read in another tab, or is retracted, on whichever server that happened. A message says nothing
// about which thread, who sent it or what it said.
//
// RULE: Whose log is read, and whose wake-ups are awaited, comes from the session's User and from nothing in
// the request: no path, query or header value can name another User.
func GetConversationStream(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.GetConversationStream"

	load := func(ctx context.Context, userID primitive.ObjectID, after int64, limit int) (model.ConversationLogPage, error) {
		return queries.LoadConversationLogAfter(ctx, session, userID, after, limit)
	}

	log, waker := newConversationStream(ctx.Request(), factory.RealtimeBroker(), user, load)

	release, refused := holdLiveStream(ctx.Response(), ctx.Request(), "conversations", user.UserID)

	if refused {
		return nil
	}

	defer release()

	// ctx.Response() (not its Writer) so echo knows the response is committed, and can flush SSE events
	if err := durablestream.Serve(ctx.Response(), ctx.Request(), log, waker, durablestream.Options{StreamID: "conversations"}); err != nil {
		return derp.Wrap(err, location, "Serving conversation stream", user.UserID)
	}

	return nil
}

// conversationLoader loads one page of a User's ConversationLog
type conversationLoader func(ctx context.Context, userID primitive.ObjectID, after int64, limit int) (model.ConversationLogPage, error)

// newConversationStream returns the reader and the waker for the User's stream.  RULE: both are built from the
// User alone.  The request only supplies the connection the waker's broker client belongs to, so nothing in it
// (path, query, header) can choose whose log is read or whose wake-ups are awaited.
func newConversationStream(request *http.Request, broker *realtime.Broker, user *model.User, load conversationLoader) (conversationLogReader, brokerWaker) {

	log := conversationLogReader{load: load, userID: user.UserID}
	waker := brokerWaker{broker: broker, request: request, objectID: user.UserID, topic: realtime.TopicConversationLog}

	return log, waker
}

// conversationLogReader reads one User's ConversationLog for durablestream
type conversationLogReader struct {
	load   conversationLoader
	userID primitive.ObjectID
}

// Read implements durablestream.Log. MongoDB returns only the entries numbered above `after`.
func (reader conversationLogReader) Read(ctx context.Context, after uint64, limit int) (durablestream.Batch, error) {

	const location = "handler.conversationLogReader.Read"

	page, err := reader.load(ctx, reader.userID, logOffset(after), limit)

	if err != nil {
		return durablestream.Batch{}, derp.Wrap(err, location, "Loading conversation log", reader.userID)
	}

	return contentFreeLogBatch(page, after, limit), nil
}
