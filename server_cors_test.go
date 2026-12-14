package main

import (
	"net/http"
	"net/http/httptest"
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
