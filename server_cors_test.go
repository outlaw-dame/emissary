package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// newCORSTestServer returns an Echo with the server's own post-routing middleware (the same call
// makeStandardRoutes makes) and one route that answers like a paged timeline.
func newCORSTestServer() *echo.Echo {

	e := echo.New()

	// The middleware never touches the Factory until a request needs it, and these requests do not
	makeStandardMiddleware(nil, e)

	e.GET("/api/v1/timelines/home", func(ctx echo.Context) error {
		ctx.Response().Header().Set("Link", `<https://example.test/api/v1/timelines/home?max_id=5>; rel="next"`)
		return ctx.String(http.StatusOK, "[]")
	})

	return e
}

// TestCORS_ExposesLink checks that a page on another origin may read the Link header, which is how the paged
// timelines name their next page.  Without it the browser hides the header and such a page cannot page.
func TestCORS_ExposesLink(t *testing.T) {

	e := newCORSTestServer()

	request := httptest.NewRequest(http.MethodGet, "/api/v1/timelines/home", nil)
	request.Header.Set("Origin", "https://app.example")
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "Link", recorder.Header().Get("Access-Control-Expose-Headers"))
	require.Empty(t, recorder.Header().Get("Access-Control-Allow-Credentials"))
}

// TestCORS_StillAllowsOnlyGet checks that exposing a header did not widen what other origins may do: a
// preflight is answered with GET as the only method, and no credentials.
func TestCORS_StillAllowsOnlyGet(t *testing.T) {

	e := newCORSTestServer()

	request := httptest.NewRequest(http.MethodOptions, "/api/v1/timelines/home", nil)
	request.Header.Set("Origin", "https://app.example")
	request.Header.Set("Access-Control-Request-Method", http.MethodDelete)
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusNoContent, recorder.Code)
	require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, http.MethodGet, recorder.Header().Get("Access-Control-Allow-Methods"))
	require.Empty(t, recorder.Header().Get("Access-Control-Allow-Credentials"))
}

// newOAuthBrowserTestServer returns an Echo with the server's own post-routing middleware and a stand-in
// for each POST route a browser app might call. Each stand-in records that it was reached, so a test can tell
// a request the middleware refused from one it let through.
func newOAuthBrowserTestServer(reached map[string]bool) *echo.Echo {

	e := echo.New()
	e.HTTPErrorHandler = errorHandler // turns the middleware's refusal into its real status code
	makeStandardMiddleware(nil, e)

	for _, path := range []string{"/oauth/token", "/oauth/revoke", "/oauth/authorize", "/api/v1/apps"} {
		e.POST(path, func(ctx echo.Context) error {
			reached[ctx.Path()] = true
			return ctx.String(http.StatusOK, "ok")
		})
	}

	return e
}

// postFromAnotherSite sends the form POST a browser makes when a page on another site calls fetch() with a
// form-encoded body and no cookies. That kind of request needs no preflight, so the browser sends it straight away.
func postFromAnotherSite(e *echo.Echo, path string) *httptest.ResponseRecorder {

	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("grant_type=authorization_code&code=abc"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Origin", "https://app.example")
	request.Header.Set("Sec-Fetch-Site", "cross-site")
	request.Header.Set("Sec-Fetch-Mode", "cors")

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)
	return recorder
}

// TestOAuth_TokenAndRevokeAcceptACrossSiteFormPost pins what a browser app (the PWA) relies on: it can exchange a
// code and revoke a token from its own origin, and the answer carries a CORS header the browser will accept.
// The wildcard is only safe because the answer never allows credentials.
func TestOAuth_TokenAndRevokeAcceptACrossSiteFormPost(t *testing.T) {

	for _, path := range []string{"/oauth/token", "/oauth/revoke"} {
		t.Run(path, func(t *testing.T) {

			reached := map[string]bool{}
			recorder := postFromAnotherSite(newOAuthBrowserTestServer(reached), path)

			require.Equal(t, http.StatusOK, recorder.Code)
			require.True(t, reached[path], "the request must get through to the handler")
			require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))
			require.Empty(t, recorder.Header().Get("Access-Control-Allow-Credentials"))
		})
	}
}

// TestOAuth_OtherPostsFromAnotherSiteAreRefused pins the other half: a page on another site cannot register a
// client or approve an authorization request, which both act with the signed-in person's cookie.
func TestOAuth_OtherPostsFromAnotherSiteAreRefused(t *testing.T) {

	for _, path := range []string{"/api/v1/apps", "/oauth/authorize"} {
		t.Run(path, func(t *testing.T) {

			reached := map[string]bool{}
			recorder := postFromAnotherSite(newOAuthBrowserTestServer(reached), path)

			require.Equal(t, http.StatusForbidden, recorder.Code)
			require.False(t, reached[path], "a refused request must not reach the handler")
			require.Empty(t, recorder.Header().Get("Access-Control-Allow-Credentials"))
		})
	}
}
