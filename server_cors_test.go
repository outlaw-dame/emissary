package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/labstack/echo/v4"
	"github.com/labstack/echo/v4/middleware"
	"github.com/stretchr/testify/require"
)

// TestCORS_ExposesLink checks that a page on another origin may read the Link header, which is how the paged
// timelines name their next page.  Without it the browser hides the header and such a page cannot page.
func TestCORS_ExposesLink(t *testing.T) {

	e := echo.New()
	e.Use(middleware.CORSWithConfig(corsConfig()))
	e.GET("/api/v1/timelines/home", func(ctx echo.Context) error {
		ctx.Response().Header().Set("Link", `<https://example.test/api/v1/timelines/home?max_id=5>; rel="next"`)
		return ctx.String(http.StatusOK, "[]")
	})

	request := httptest.NewRequest(http.MethodGet, "/api/v1/timelines/home", nil)
	request.Header.Set("Origin", "https://app.example")
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))
	require.Equal(t, "Link", recorder.Header().Get("Access-Control-Expose-Headers"))
	require.Empty(t, recorder.Header().Get("Access-Control-Allow-Credentials"))
}

// TestCORS_StillAllowsOnlyGet checks that exposing a header did not widen what other origins may do
func TestCORS_StillAllowsOnlyGet(t *testing.T) {

	config := corsConfig()
	require.Equal(t, []string{http.MethodGet}, config.AllowMethods)
	require.Equal(t, []string{"*"}, config.AllowOrigins)
	require.False(t, config.AllowCredentials)
	require.Equal(t, []string{"Link"}, config.ExposeHeaders)
}
