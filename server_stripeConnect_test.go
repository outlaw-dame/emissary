package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/benpate/derp"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// newStripeConnectRoutes builds the real route table behind the real middleware. The Factory is nil,
// so a request that gets as far as a handler panics. That is what lets these tests tell a request the
// middleware refused from one it let through.
func newStripeConnectRoutes() *echo.Echo {

	e := echo.New()
	e.HTTPErrorHandler = func(err error, ctx echo.Context) {
		_ = ctx.NoContent(derp.ErrorCode(err))
	}

	makeStandardMiddleware(nil, e)
	makeApplicationRoutes(nil, e)

	return e
}

// stripeConnectPost sends a form post to the connect route and reports the status, and whether the
// request got past the middleware into the handler.
func stripeConnectPost(e *echo.Echo, headers map[string]string) (code int, reachedHandler bool) {

	request := httptest.NewRequest(http.MethodPost, "/.stripe-connect/connect", strings.NewReader("merchantAccountId="))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	for name, value := range headers {
		request.Header.Set(name, value)
	}

	recorder := httptest.NewRecorder()

	defer func() {
		if recover() != nil {
			reachedHandler = true
		}
	}()

	e.ServeHTTP(recorder, request)

	return recorder.Code, recorder.Code != http.StatusForbidden
}

// Another website must not be able to make a signed-in member's browser start the Stripe flow
func TestStripeConnect_CrossOriginPostIsRefused(t *testing.T) {

	e := newStripeConnectRoutes()

	cases := map[string]map[string]string{
		"cross-site fetch metadata": {"Sec-Fetch-Site": "cross-site"},
		"sibling site":              {"Sec-Fetch-Site": "same-site"},
		"foreign origin":            {"Origin": "https://evil.example"},
	}

	for name, headers := range cases {
		code, reached := stripeConnectPost(e, headers)
		require.Equal(t, http.StatusForbidden, code, name)
		require.False(t, reached, name)
	}

	// The same request from this site gets through to the handler (which panics here, with no Factory)
	_, reached := stripeConnectPost(e, map[string]string{"Sec-Fetch-Site": "same-origin"})
	require.True(t, reached, "the route must exist for POST, or the 403s above prove nothing")
}

// GET and HEAD are registered for the confirm page, POST for the action, and nothing else is
func TestStripeConnect_RouteMethods(t *testing.T) {

	e := makeTestRoutes()

	methods := map[string]bool{}

	for _, route := range e.Routes() {
		if route.Path == "/.stripe-connect/connect" {
			methods[route.Method] = true
		}
	}

	require.Equal(t, map[string]bool{http.MethodGet: true, http.MethodHead: true, http.MethodPost: true}, methods)
}
