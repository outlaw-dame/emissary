package handler

import (
	"context"
	"encoding/json"
	"math"
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/durablestream"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetAccessStream serves the session's Identity's AccessLog as a Durable Stream (tools/durablestream). Each
// message means "what you may read has changed", so a page showing a paywall can reload when a purchase lands,
// on whichever server it was made. It answers only a session that already holds an Identity (a guest, or a
// User whose session was given one), and never creates one: a GET must not write.
func GetAccessStream(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	const location = "handler.GetAccessStream"

	authorization := getAuthorization(ctx)

	if authorization.IdentityID.IsZero() {
		return refuseAccessStream(ctx)
	}

	log := accessLogReader{session: session, identityID: authorization.IdentityID}
	waker := brokerWaker{broker: factory.RealtimeBroker(), request: ctx.Request(), objectID: authorization.IdentityID, topic: realtime.TopicAccessLog}

	release, refused := holdLiveStream(ctx.Response(), ctx.Request(), "access", authorization.IdentityID)

	if refused {
		return nil
	}

	defer release()

	// ctx.Response() (not its Writer) so echo knows the response is committed, and can flush SSE events
	if err := durablestream.Serve(ctx.Response(), ctx.Request(), log, waker, durablestream.Options{StreamID: "access"}); err != nil {
		return derp.Wrap(err, location, "Serving access stream", authorization.IdentityID)
	}

	return nil
}

// refuseAccessStream answers a session with no Identity.  RULE: a plain 401, never an error: the error handler
// turns an Unauthorized error into a 303 to /signin, which a stream reader would follow and receive as an HTML
// page.  The reader is a script, and a 401 is what tells it to stop asking.
func refuseAccessStream(ctx echo.Context) error {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	return ctx.NoContent(http.StatusUnauthorized)
}

// accessLogReader reads one Identity's AccessLog for durablestream
type accessLogReader struct {
	session    data.Session
	identityID primitive.ObjectID
}

// contentFreeLogMessage is the JSON a browser receives for each entry of a log that carries no content
// (the access and conversation logs). It says only that something changed, and when.
type contentFreeLogMessage struct {
	Sequence   int64 `json:"seq"`
	CreateDate int64 `json:"createDate"`
}

// Read implements durablestream.Log. MongoDB returns only the entries numbered above `after`.
func (reader accessLogReader) Read(ctx context.Context, after uint64, limit int) (durablestream.Batch, error) {

	const location = "handler.accessLogReader.Read"

	page, err := queries.LoadAccessLogAfter(ctx, reader.session, reader.identityID, logOffset(after), limit)

	if err != nil {
		return durablestream.Batch{}, derp.Wrap(err, location, "Loading access log", reader.identityID)
	}

	return contentFreeLogBatch(page, after, limit), nil
}

// logOffset converts a stream offset into the sequence to read after.  No sequence exceeds MaxInt64, so a
// larger offset is past the tail whatever it is.
func logOffset(after uint64) int64 {

	if after < math.MaxInt64 {
		return int64(after)
	}

	return math.MaxInt64
}

// contentFreeLogBatch turns a loaded page into the batch a reader at `after` should receive. The access log
// and the conversation log share it, because their entries have the same two fields. The page is already
// filtered in the database; this filters again so the batch is right for any page it is given.
func contentFreeLogBatch(page model.AccessLogPage, after uint64, limit int) durablestream.Batch {

	result := durablestream.Batch{}

	if page.Sequence > 0 {
		result.Tail = uint64(page.Sequence)
	}

	if page.Earliest > 0 {
		result.Earliest = uint64(page.Earliest)
	}

	for _, entry := range page.Entries {

		if len(result.Messages) >= limit {
			break
		}

		if entry.Sequence <= 0 || uint64(entry.Sequence) <= after {
			continue
		}

		encoded, err := json.Marshal(contentFreeLogMessage{Sequence: entry.Sequence, CreateDate: entry.CreateDate})

		if err != nil {
			continue // a struct of ints always marshals; this is only defensive
		}

		result.Messages = append(result.Messages, durablestream.Message{
			Sequence: uint64(entry.Sequence),
			Data:     encoded,
		})
	}

	return result
}
