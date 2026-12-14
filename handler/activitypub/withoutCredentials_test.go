package activitypub

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/benpate/hannibal/router"
	"github.com/benpate/hannibal/validator"
	"github.com/rs/zerolog"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestWithoutCredentials pins the copy: credentials gone, everything a signature needs kept, the body shared,
// and the original untouched.
func TestWithoutCredentials(t *testing.T) {

	original := httptest.NewRequest(http.MethodPost, "http://localhost/@me/outbox", strings.NewReader(`{"type":"Create"}`))
	original.Header.Set("Authorization", "Bearer secret-token")
	original.Header.Set("Cookie", "Authorization=secret-session")
	original.Header.Set("Proxy-Authorization", "Basic c2VjcmV0")
	original.Header.Set("Signature", `keyId="https://example.com/@a#main-key",signature="AAAA"`)
	original.Header.Set("Digest", "SHA-256=AAAA")

	result := WithoutCredentials(original)

	require.Empty(t, result.Header.Get("Authorization"))
	require.Empty(t, result.Header.Get("Cookie"))
	require.Empty(t, result.Header.Get("Proxy-Authorization"))
	require.NotEmpty(t, result.Header.Get("Signature"))
	require.NotEmpty(t, result.Header.Get("Digest"))

	require.Equal(t, "Bearer secret-token", original.Header.Get("Authorization"))
	require.Equal(t, "Authorization=secret-session", original.Header.Get("Cookie"))

	body, err := io.ReadAll(result.Body)
	require.NoError(t, err)
	require.Equal(t, `{"type":"Create"}`, string(body))
}

// TestWithoutCredentials_KeepsSecretsOutOfTheDebugDump runs hannibal's router at debug level, which prints each
// request it receives, and checks that a request passed through WithoutCredentials prints no credential.  The
// two-server live run found a session cookie in the log this way, from a client-to-server outbox POST.
func TestWithoutCredentials_KeepsSecretsOutOfTheDebugDump(t *testing.T) {

	dump := func(request *http.Request) string {
		return printedBy(t, func() {
			_, _ = router.ReceiveRequest(request, nil, router.WithValidators(validator.NewMatchActor("https://example.com/@a")))
		})
	}

	request := func() *http.Request {
		return requestWithCredentials("http://localhost/@me/outbox", `{"type":"Create","actor":"https://example.com/@a"}`)
	}

	// Without the copy the dump carries both, which is what this guards against
	unguarded := dump(request())
	require.Contains(t, unguarded, "secret-token")
	require.Contains(t, unguarded, "secret-session")

	guarded := dump(WithoutCredentials(request()))
	require.Contains(t, guarded, "Hannibal ReceiveRequest", "the dump still runs")
	require.NotContains(t, guarded, "secret-token")
	require.NotContains(t, guarded, "secret-session")
}

// TestReceiveRequest_DebugDumpHasNoCredentials checks the inbox funnel itself, so every inbox that uses it is
// covered without its own copy.
func TestReceiveRequest_DebugDumpHasNoCredentials(t *testing.T) {

	printed := printedBy(t, func() {
		_, _ = ReceiveRequest(requestWithCredentials("http://localhost/inbox", `{"type":"Create","actor":"https://good.example/@friend"}`), nil, &fakeKeyFinder{}, &fakeChecker{}, nil, primitive.NilObjectID)
	})

	require.Contains(t, printed, "Hannibal ReceiveRequest", "the dump still runs")
	require.NotContains(t, printed, "secret-token")
	require.NotContains(t, printed, "secret-session")
}

// requestWithCredentials returns a POST carrying a bearer token and a session cookie
func requestWithCredentials(url string, body string) *http.Request {
	result := httptest.NewRequest(http.MethodPost, url, strings.NewReader(body))
	result.Header.Set("Authorization", "Bearer secret-token")
	result.Header.Set("Cookie", "Authorization=secret-session")
	return result
}

// printedBy runs fn at debug level and returns what it printed to standard output, where hannibal's router
// writes its request dump
func printedBy(t *testing.T, fn func()) string {

	t.Helper()

	previous := zerolog.GlobalLevel()
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
		defer zerolog.SetGlobalLevel(previous)

		reader, writer, err := os.Pipe()
		require.NoError(t, err)

		stdout := os.Stdout
		os.Stdout = writer

	fn()

	os.Stdout = stdout
	require.NoError(t, writer.Close())

	printed, err := io.ReadAll(reader)
	require.NoError(t, err)
	return string(printed)
}
