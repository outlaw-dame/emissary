package mastodon

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// creditsFor calls the real handler for a request to the given host
func (test followTestServer) creditsFor(method string, host string) (*httptest.ResponseRecorder, error) {

	request := httptest.NewRequest(method, "/api/v1/emissary/credits", nil)
	request.Host = host
	recorder := httptest.NewRecorder()

	err := GetCredits(test.server)(echo.New().NewContext(request, recorder))
	return recorder, err
}

// GetCredits finds the Domain from the request's host, answers with that Domain's sources, and
// refuses a host that no Domain serves
func TestGetCredits_FindsTheDomainByHost(t *testing.T) {

	server := newFollowTestServer(t)

	// A fresh Domain reads the default sources, which include FediDB and fedidevs.com
	recorder, err := server.creditsFor(http.MethodGet, server.hostname)
	require.NoError(t, err)
	require.Equal(t, []string{"fedidb", "fedidevs"}, creditIDs(decodeCredits(t, recorder)))
	require.Equal(t, "public, max-age=3600", recorder.Header().Get("Cache-Control"))
	require.Contains(t, recorder.Header().Values("Vary"), "Host, X-Forwarded-Host")

	// HEAD asks for the same headers
	recorder, err = server.creditsFor(http.MethodHead, server.hostname)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, recorder.Code)

	// The host may be in capital letters: the lookup normalizes it
	recorder, err = server.creditsFor(http.MethodGet, "LOCALHOST")
	require.NoError(t, err)
	require.Equal(t, []string{"fedidb", "fedidevs"}, creditIDs(decodeCredits(t, recorder)))

	// A host that no Domain serves gets an error and no credits
	recorder, err = server.creditsFor(http.MethodGet, "elsewhere.example")
	require.Error(t, err)
	require.Empty(t, recorder.Body.String())
}

// The answer follows the Domain's settings: turning the source off removes the credit on the next request
func TestGetCredits_FollowsTheDomainsSources(t *testing.T) {

	server := newFollowTestServer(t)

	session, cancel, err := server.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	writable := model.NewWritableDomain()
	require.NoError(t, server.domain.Domain().Load(session, &writable))
	writable.Data[model.DomainDataDiscoverySources] = "none"
	require.NoError(t, server.domain.Domain().Save(session, &writable, "test"))

	recorder, err := server.creditsFor(http.MethodGet, server.hostname)
	require.NoError(t, err)
	require.JSONEq(t, "[]", recorder.Body.String())
}
