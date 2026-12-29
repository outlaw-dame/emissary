package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// guestSigninPost sends a form post to a guest sign-in route, and reports the status and whether the request
// got past the middleware into the handler (which panics here, because the Factory is nil)
func guestSigninPost(path string, headers map[string]string) (code int, reachedHandler bool) {

	e := newStripeConnectRoutes()

	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader("identifier=a%40example.test"))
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

// Another website must not be able to post a guest code to this browser (which would sign a visitor in as the
// attacker's guest), or make it send codes
func TestGuestSignin_CrossOriginPostIsRefused(t *testing.T) {

	for _, path := range []string{"/@guest/signin/sometoken", "/@guest/signin"} {

		for name, headers := range map[string]map[string]string{
			"cross-site fetch metadata": {"Sec-Fetch-Site": "cross-site"},
			"foreign origin":            {"Origin": "https://evil.example"},
		} {
			code, reached := guestSigninPost(path, headers)
			require.Equal(t, http.StatusForbidden, code, "%s %s", path, name)
			require.False(t, reached, "%s %s", path, name)
		}

		// The same request from this site reaches the handler, so the 403s above prove something
		_, reached := guestSigninPost(path, map[string]string{"Sec-Fetch-Site": "same-origin"})
		require.True(t, reached, path)
	}
}

// The emailed link is GET and HEAD for the confirm page, and POST for the sign-in, and nothing else
func TestGuestSignin_RouteMethods(t *testing.T) {

	e := makeTestRoutes()
	methods := map[string]map[string]bool{}

	for _, route := range e.Routes() {
		if strings.HasPrefix(route.Path, "/@guest/signin") {
			if methods[route.Path] == nil {
				methods[route.Path] = map[string]bool{}
			}
			methods[route.Path][route.Method] = true
		}
	}

	all := map[string]bool{http.MethodGet: true, http.MethodHead: true, http.MethodPost: true}
	require.Equal(t, all, methods["/@guest/signin"])
	require.Equal(t, all, methods["/@guest/signin/:jwt"])
}
