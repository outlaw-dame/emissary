package handler

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
)

// countingBody counts the bytes taken from it, and can fail after its data runs out
type countingBody struct {
	reader io.Reader
	read   int
	closed bool
}

func newCountingBody(data string) *countingBody {
	return &countingBody{reader: strings.NewReader(data)}
}

func (body *countingBody) Read(p []byte) (int, error) {
	n, err := body.reader.Read(p)
	body.read += n
	return n, err
}

func (body *countingBody) Close() error {
	body.closed = true
	return nil
}

// post builds a POST whose body is the given reader, with the given declared length
func post(body io.ReadCloser, length int64, contentType string) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/@me/pub/inbox", nil)
	request.Body = body
	request.ContentLength = length
	if contentType != "" {
		request.Header.Set("Content-Type", contentType)
	}
	return request
}

// readAll is a transaction callback that reads the whole request body, as an inbox handler does
func readAll(request *http.Request, seen *[]string) data.TransactionCallbackFunc {
	return func(data.Session) (any, error) {
		body, err := io.ReadAll(request.Body)
		*seen = append(*seen, string(body))
		return nil, err
	}
}

// The database driver runs a transaction callback again when the first try hits a transient error, such as a
// write conflict.  Every try must see the whole body, or the handler answers 400 to a delivery that was fine.
func TestReplayBody_EveryRetryReadsTheWholeBody(t *testing.T) {

	const payload = `{"type":"Accept","actor":"https://remote.example/@a"}`

	for name, length := range map[string]int64{"sized": int64(len(payload)), "chunked": -1} {
		t.Run(name, func(t *testing.T) {
			request := post(newCountingBody(payload), length, "application/activity+json")

			var seen []string
			callback := replayBody(request, readAll(request, &seen))

			for range 3 {
				_, err := callback(nil)
				require.NoError(t, err)
			}

			require.Equal(t, []string{payload, payload, payload}, seen)
		})
	}
}

// A first attempt that stops reading partway (a signature check that fails, a handler that returns early)
// leaves the rest of the stream unread.  The retry must get the recorded part and then the rest, in order.
func TestReplayBody_RetryAfterPartialRead(t *testing.T) {

	const payload = "0123456789abcdefghij"
	source := newCountingBody(payload)
	request := post(source, -1, "application/json")

	var seen []string
	attempt := 0

	callback := replayBody(request, func(data.Session) (any, error) {
		attempt++
		if attempt == 1 {
			part := make([]byte, 6)
			_, err := io.ReadFull(request.Body, part)
			seen = append(seen, string(part))
			return nil, err
		}
		body, err := io.ReadAll(request.Body)
		seen = append(seen, string(body))
		return nil, err
	})

	_, err := callback(nil)
	require.NoError(t, err)
	require.Equal(t, 6, source.read, "only what the handler asked for is read")

	_, err = callback(nil)
	require.NoError(t, err)
	require.Equal(t, []string{"012345", payload}, seen)
}

// A request refused before it reads anything must cost nothing: no bytes taken from the connection
func TestReplayBody_RejectedBeforeReadingReadsNothing(t *testing.T) {

	source := newCountingBody(strings.Repeat("x", 4096))
	request := post(source, 4096, "application/activity+json")

	refused := errors.New("unknown user")
	callback := replayBody(request, func(data.Session) (any, error) { return nil, refused })

	_, err := callback(nil)
	require.ErrorIs(t, err, refused)
	require.Zero(t, source.read)
}

// Once a handler has read more than the limit, the start of the body is gone.  A retry is answered 413 and
// the callback does not run on a truncated body.
func TestReplayBody_RetryPastTheLimitIsRefused(t *testing.T) {

	big := strings.Repeat("x", replayBodyLimit+10)

	for name, length := range map[string]int64{"chunked": -1, "short declared": 100} {
		t.Run(name, func(t *testing.T) {
			request := post(newCountingBody(big), length, "application/json")

			runs := 0
			callback := replayBody(request, func(data.Session) (any, error) {
				runs++
				body, err := io.ReadAll(request.Body)
				require.Len(t, body, len(big), "the first attempt streams the whole body")
				return nil, err
			})

			_, err := callback(nil)
			require.NoError(t, err)

			_, err = callback(nil)
			require.Error(t, err)
			require.Equal(t, http.StatusRequestEntityTooLarge, derp.ErrorCode(err))
			require.Equal(t, 1, runs)
		})
	}
}

// Exactly the limit still replays
func TestReplayBody_ExactlyTheLimitReplays(t *testing.T) {

	payload := strings.Repeat("y", replayBodyLimit)
	request := post(newCountingBody(payload), -1, "application/json")

	var seen []string
	callback := replayBody(request, readAll(request, &seen))

	for range 2 {
		_, err := callback(nil)
		require.NoError(t, err)
	}
	require.Equal(t, []string{payload, payload}, seen)
}

// A body declared past the limit, and any multipart body, is an upload: it is not recorded, so the request
// body is the original stream and a retry is not given a copy
func TestReplayBody_UploadsStreamUntouched(t *testing.T) {

	big := strings.Repeat("x", replayBodyLimit+1)

	cases := map[string]*http.Request{
		"declared too big":  post(newCountingBody(big), int64(len(big)), "application/octet-stream"),
		"multipart":         post(newCountingBody("--b\r\n\r\nhi\r\n--b--"), 17, "multipart/form-data; boundary=b"),
		"multipart chunked": post(newCountingBody("--b--"), -1, "Multipart/Form-Data; boundary=b"),
	}

	for name, request := range cases {
		t.Run(name, func(t *testing.T) {
			original := request.Body

			var inside io.ReadCloser
			callback := replayBody(request, func(data.Session) (any, error) {
				inside = request.Body
				return nil, nil
			})

			_, err := callback(nil)
			require.NoError(t, err)
			require.Same(t, original, inside)
		})
	}
}

// A request with no body needs nothing done
func TestReplayBody_NoBody(t *testing.T) {

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/x", nil),
		httptest.NewRequest(http.MethodPost, "/x", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("")),
	} {
		var seen []string
		callback := replayBody(request, readAll(request, &seen))

		for range 2 {
			_, err := callback(nil)
			require.NoError(t, err)
		}
		require.Equal(t, []string{"", ""}, seen)
	}
}

// A body whose read failed (the connection dropped) cannot be retried: the retry is answered 400 and the
// callback does not run again
func TestReplayBody_UnreadableBodyIsRefusedOnRetry(t *testing.T) {

	request := post(io.NopCloser(io.MultiReader(strings.NewReader("{\"a\":"), brokenReader{})), -1, "application/json")

	runs := 0
	callback := replayBody(request, func(data.Session) (any, error) {
		runs++
		_, err := io.ReadAll(request.Body)
		return nil, err
	})

	_, err := callback(nil)
	require.Error(t, err, "the handler sees the read failure on the first attempt")

	_, err = callback(nil)
	require.Error(t, err)
	require.Equal(t, http.StatusBadRequest, derp.ErrorCode(err))
	require.Equal(t, 1, runs)
}

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
