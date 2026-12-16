package handler

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/benpate/data"
	"github.com/stretchr/testify/require"
)

// readBodyAttempt is a transaction callback that reads the whole request body, as an inbox handler does
func readBodyAttempt(request *http.Request, seen *[]string) data.TransactionCallbackFunc {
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
	request := httptest.NewRequest(http.MethodPost, "/@me/pub/inbox", strings.NewReader(payload))

	var seen []string
	callback, err := replayBody(request, readBodyAttempt(request, &seen))
	require.NoError(t, err)

	for range 3 {
		_, err = callback(nil)
		require.NoError(t, err)
	}

	require.Equal(t, []string{payload, payload, payload}, seen)
}

// A body with no known length, or one past the limit, is left to stream: it is not copied into memory, and the
// first try still reads all of it
func TestReplayBody_LeavesBigAndUnsizedBodiesAlone(t *testing.T) {

	big := strings.Repeat("x", replayBodyLimit+1)
	request := httptest.NewRequest(http.MethodPost, "/api/v2/media", nil)
	original := &trackedBody{Reader: strings.NewReader(big)}
	request.Body = original
	request.ContentLength = int64(len(big))

	var seen []string
	callback, err := replayBody(request, readBodyAttempt(request, &seen))
	require.NoError(t, err)
	require.Same(t, original, request.Body, "a body over the limit is not touched")

	_, err = callback(nil)
	require.NoError(t, err)
	require.Equal(t, []string{big}, seen)

	unsized := httptest.NewRequest(http.MethodPost, "/api/v1/statuses", nil)
	body := &trackedBody{Reader: strings.NewReader("a=b")}
	unsized.Body = body
	unsized.ContentLength = -1

	_, err = replayBody(unsized, func(data.Session) (any, error) { return nil, nil })
	require.NoError(t, err)
	require.Same(t, body, unsized.Body, "a body of unknown length is not touched")
}

// A request with no body, or an empty one, needs nothing done
func TestReplayBody_NoBody(t *testing.T) {

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/x", nil),
		httptest.NewRequest(http.MethodPost, "/x", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/x", strings.NewReader("")),
	} {
		var seen []string
		callback, err := replayBody(request, readBodyAttempt(request, &seen))
		require.NoError(t, err)

		_, err = callback(nil)
		require.NoError(t, err)
		_, err = callback(nil)
		require.NoError(t, err)
		require.Equal(t, []string{"", ""}, seen)
	}
}

// A body that cannot be read is refused up front as a bad request, before any transaction opens
func TestReplayBody_UnreadableBody(t *testing.T) {

	request := httptest.NewRequest(http.MethodPost, "/x", io.NopCloser(brokenReader{}))
	request.ContentLength = 10

	_, err := replayBody(request, func(data.Session) (any, error) { t.Fatal("must not run"); return nil, nil })
	require.Error(t, err)
}

type trackedBody struct{ io.Reader }

func (*trackedBody) Close() error { return nil }

type brokenReader struct{}

func (brokenReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }
