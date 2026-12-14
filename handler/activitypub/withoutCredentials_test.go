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
	original.Header.Set("Set-Cookie", "session=secret")
	original.Header.Set("Signature", `keyId="https://example.com/@a#main-key",signature="AAAA"`)
	original.Header.Set("Digest", "SHA-256=AAAA")

	result := WithoutCredentials(original)

	require.Empty(t, result.Header.Get("Authorization"))
	require.Empty(t, result.Header.Get("Cookie"))
	require.Empty(t, result.Header.Get("Proxy-Authorization"))
	require.Empty(t, result.Header.Get("Set-Cookie"))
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
// writes its request dump.  Standard output and the log level are put back even if fn panics.
func printedBy(t *testing.T, fn func()) string {

	t.Helper()

	reader, writer, err := os.Pipe()
	require.NoError(t, err)

	previousLevel := zerolog.GlobalLevel()
	previousStdout := os.Stdout

	func() {
		zerolog.SetGlobalLevel(zerolog.DebugLevel)
		os.Stdout = writer

		defer func() {
			os.Stdout = previousStdout
			zerolog.SetGlobalLevel(previousLevel)
		}()

		fn()
	}()

	require.NoError(t, writer.Close())

	printed, err := io.ReadAll(reader)
	require.NoError(t, err)
	return string(printed)
}

// TestReceiveClientRequest_DebugDumpHasNoCredentials pins what the outbox route hands the router: none of the
// credential headers, and no token in the query string, appears in the debug dump.  Reverting PostOutbox's
// call to the stripping function is the one thing this cannot see; the call is a single line.
func TestReceiveClientRequest_DebugDumpHasNoCredentials(t *testing.T) {

	headers := map[string]string{
		"Authorization":       "Bearer hdr-authorization",
		"Cookie":              "Authorization=hdr-cookie",
		"Set-Cookie":          "session=hdr-set-cookie",
		"Proxy-Authorization": "Basic hdr-proxy",
	}

	build := func() *http.Request {
		request := httptest.NewRequest(http.MethodPost, "http://localhost/@me/outbox?access_token=qs-access&token=qs-token&Password=qs-password&keep=visible", strings.NewReader(`{"type":"Create","actor":"https://example.com/@a"}`))
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		return request
	}

	printed := printedBy(t, func() {
		_, _ = ReceiveClientRequest(build(), nil, router.WithValidators(validator.NewMatchActor("https://example.com/@a")))
	})

	require.Contains(t, printed, "Hannibal ReceiveRequest", "the dump still runs")
	require.Contains(t, printed, "keep=visible", "harmless parameters are left alone")

	for _, secret := range []string{"hdr-authorization", "hdr-cookie", "hdr-proxy", "qs-access", "qs-token", "qs-password"} {
		require.NotContains(t, printed, secret)
	}

	require.NotContains(t, printed, "hdr-set-cookie", "Set-Cookie is a response header, but a client can send one")
}

func TestWithoutQueryCredentials(t *testing.T) {

	clean := func(target string) *http.Request {
		return WithoutQueryCredentials(httptest.NewRequest(http.MethodPost, target, nil))
	}

	require.Equal(t, "keep=1", clean("http://localhost/x?keep=1&ACCESS_TOKEN=a&refresh_token=b&id_token=c&api_key=d&apikey=e&secret=f").URL.RawQuery)
	require.Equal(t, "", clean("http://localhost/x").URL.RawQuery)
	require.Equal(t, "", clean("http://localhost/x?token=a%zz").URL.RawQuery, "a query that cannot be parsed is dropped")
	require.Equal(t, "/x?keep=1", clean("http://localhost/x?keep=1&token=a").RequestURI, "the request line a server set follows the query")

	original := httptest.NewRequest(http.MethodPost, "http://localhost/x?token=a", nil)
	WithoutQueryCredentials(original)
	require.Equal(t, "token=a", original.URL.RawQuery, "the original keeps its query")
}
