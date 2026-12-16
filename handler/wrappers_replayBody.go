package handler

import (
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"

	"github.com/benpate/data"
	"github.com/benpate/derp"
)

// replayBodyLimit is the most request body that is remembered so a retried transaction can read it again.
// Inbox and outbox activities and API forms are far smaller.
const replayBodyLimit = 1 << 20

// replayBody wraps a transaction callback so every attempt reads the request body from its first byte.
//
// The database driver runs a transaction's callback again when an attempt hits a transient error, such as a
// write conflict with a request that came in a moment before.  The first attempt consumes the body, so
// without this the next one reads nothing, and an inbox delivery that was fine is answered 400 ("unexpected
// end of JSON input").  The sender does not try a 400 again, so the activity is lost.
//
// Nothing is read up front.  The body is recorded only as the handler consumes it, so a request that is
// refused before it reads anything (unknown user, bad token, failed signature) costs nothing, and a slow
// sender holds only the bytes that have actually arrived.  On a retry the recorded bytes are replayed, then
// the rest of the original stream is read as normal.  Chunked bodies work the same way.
//
// Limits:
//   - At most replayBodyLimit bytes are recorded.  If a handler reads past that and the transaction then
//     retries, the start of the body is gone, so the retry is answered 413 instead of running on a
//     truncated body.
//   - If the body could not be read the first time (the connection dropped), a retry is answered 400.
//   - Multipart bodies and bodies declared larger than replayBodyLimit are uploads.  They are never
//     recorded, so they stream straight through, and a retry sees only what the first attempt left unread.
func replayBody(request *http.Request, callback data.TransactionCallbackFunc) data.TransactionCallbackFunc {

	if !isReplayable(request) {
		return callback
	}

	recorder := &bodyRecorder{source: request.Body}
	attempts := 0

	return func(session data.Session) (any, error) {

		attempts++

		if attempts > 1 {
			if err := recorder.canReplay(); err != nil {
				return nil, err
			}
		}

		request.Body = &bodyReplay{recorder: recorder}
		return callback(session)
	}
}

// isReplayable returns TRUE for requests whose body should be recorded.  Uploads are excluded, either by
// content type or by a declared size past the limit.
func isReplayable(request *http.Request) bool {

	if request.Body == nil || request.Body == http.NoBody {
		return false
	}

	if request.ContentLength > replayBodyLimit {
		return false
	}

	mediaType, _, _ := mime.ParseMediaType(request.Header.Get("Content-Type"))
	return !strings.HasPrefix(mediaType, "multipart/")
}

// bodyRecorder reads from the original body and keeps the first replayBodyLimit bytes of what it returned
type bodyRecorder struct {
	mutex    sync.Mutex
	source   io.ReadCloser
	recorded []byte
	overflow bool  // TRUE when more than replayBodyLimit bytes were read, so the start is no longer held
	done     bool  // TRUE once the source returned an error or EOF
	err      error // the error that ended the source
}

// canReplay returns an error if a new attempt cannot be given the body from its start
func (recorder *bodyRecorder) canReplay() error {

	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()

	if recorder.overflow {
		return derp.Internal("handler.replayBody", "Request body is too large to retry", derp.WithCode(http.StatusRequestEntityTooLarge))
	}

	if recorder.done && recorder.err != io.EOF {
		return derp.Wrap(recorder.err, "handler.replayBody", "Request body could not be read", derp.WithBadRequest())
	}

	return nil
}

// bodyReplay is one attempt's view of the body: recorded bytes first, then whatever is left of the source
type bodyReplay struct {
	recorder *bodyRecorder
	offset   int
}

func (view *bodyReplay) Read(p []byte) (int, error) {

	recorder := view.recorder
	recorder.mutex.Lock()
	defer recorder.mutex.Unlock()

	if len(p) == 0 {
		return 0, nil
	}

	if view.offset < len(recorder.recorded) {
		n := copy(p, recorder.recorded[view.offset:])
		view.offset += n
		return n, nil
	}

	if recorder.done {
		return 0, recorder.err
	}

	n, err := recorder.source.Read(p)

	if n > 0 {
		if !recorder.overflow && len(recorder.recorded)+n > replayBodyLimit {
			recorder.overflow = true
			recorder.recorded = nil // free it; no retry can use it
		}

		if !recorder.overflow {
			recorder.recorded = append(recorder.recorded, p[:n]...)
			view.offset += n
		}
	}

	if err != nil {
		recorder.done = true
		recorder.err = err
	}

	return n, err
}

// Close does nothing.  The server closes the original body when the request ends.
func (view *bodyReplay) Close() error {
	return nil
}
