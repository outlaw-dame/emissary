package handler

import (
	"bytes"
	"io"
	"net/http"

	"github.com/benpate/data"
	"github.com/benpate/derp"
)

// replayBodyLimit is the largest request body that is kept in memory so a retried transaction can read it
// again.  Inbox and outbox activities and API forms are far smaller.  A bigger body (an upload) streams, as
// it always did.
const replayBodyLimit = 1 << 20

// replayBody returns a transaction callback that hands the request's body to every attempt from the start.
//
// The database driver runs a transaction's callback again when an attempt hits a transient error, such as a
// write conflict with a request that came in a moment before.  The first attempt reads the body to its end,
// so without this the next one reads nothing, and an inbox delivery that was fine is answered 400 ("unexpected
// end of JSON input").  The sender does not try a 400 again, so the activity is lost.
//
// Only a body whose size is known and within replayBodyLimit is copied.  Anything else is left alone.
func replayBody(request *http.Request, callback data.TransactionCallbackFunc) (data.TransactionCallbackFunc, error) {

	const location = "handler.replayBody"

	if request.Body == nil || request.Body == http.NoBody || request.ContentLength <= 0 || request.ContentLength > replayBodyLimit {
		return callback, nil
	}

	body, err := io.ReadAll(io.LimitReader(request.Body, replayBodyLimit+1))

	if err != nil {
		return nil, derp.Wrap(err, location, "Reading request body", derp.WithBadRequest())
	}

	return func(session data.Session) (any, error) {
		request.Body = io.NopCloser(bytes.NewReader(body))
		return callback(session)
	}, nil
}
