package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EmissarySocial/emissary/handler"
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot"
	tootecho "github.com/benpate/toot-echo"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/route"
	"github.com/benpate/toot/txn"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// TestEcho_LastRegistrationWins confirms the Echo behaviour server.go relies on: registering a second handler
// for the same method and path replaces the first
func TestEcho_LastRegistrationWins(t *testing.T) {

	e := echo.New()
	e.GET("/x", func(ctx echo.Context) error { return ctx.String(http.StatusOK, "first") })
	e.GET("/x", func(ctx echo.Context) error { return ctx.String(http.StatusOK, "second") })

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/x", nil))

	require.Equal(t, "second", recorder.Body.String())
}

// TestRoutes_SuggestionsAfterTootEcho confirms that a handler registered after toot-echo answers the route, even
// when the toot API it registered does define GetSuggestions
func TestRoutes_SuggestionsAfterTootEcho(t *testing.T) {

	e := echo.New()
	tootecho.Register(e, toot.API[model.Authorization]{
		GetSuggestions: func(model.Authorization, txn.GetSuggestions) ([]object.Suggestion, error) {
			return []object.Suggestion{}, nil
		},
	})

	e.GET(route.GetSuggestions, func(ctx echo.Context) error { return ctx.String(http.StatusTeapot, "emissary") })

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, route.GetSuggestions, nil))

	require.Equal(t, http.StatusTeapot, recorder.Code)
	require.Equal(t, "emissary", recorder.Body.String())
}

// TestRoutes_SuggestionsAnswerHere confirms that Emissary's own handlers answer the suggestions routes in the
// production route table, never toot-echo's, whose Suggestion has no `sources`
func TestRoutes_SuggestionsAnswerHere(t *testing.T) {

	// The toot API leaves GetSuggestions unset, so toot-echo registers nothing at that path
	require.Nil(t, handler.Mastodon(nil).GetSuggestions)
	require.Nil(t, handler.Mastodon(nil).DeleteSuggestion)

	e := makeTestRoutes()

	// Echo wraps every handler it registers, so the route's Name (the original handler's function name)
	// identifies it.  Echo keeps one Route per method and path, the last registered.
	names := make(map[string]string)

	for _, registered := range e.Routes() {
		names[registered.Method+" "+registered.Path] = registered.Name
	}

	require.Contains(t, names["GET /api/v2/suggestions"], "handler/mastodon.GetSuggestionsV2.")
	require.Contains(t, names["HEAD /api/v2/suggestions"], "handler/mastodon.GetSuggestionsV2.")
	require.Contains(t, names["GET /api/v1/suggestions"], "handler/mastodon.GetSuggestionsV1.")
	require.Contains(t, names["HEAD /api/v1/suggestions"], "handler/mastodon.GetSuggestionsV1.")
	require.Contains(t, names["DELETE /api/v1/suggestions/:account_id"], "handler/mastodon.DeleteSuggestion.")

	// And it answers: a request with no Bearer token is refused before the (nil) Factory is touched
	e.HTTPErrorHandler = errorHandler

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodGet, "https://social.example/api/v2/suggestions", nil),
		httptest.NewRequest(http.MethodGet, "https://social.example/api/v1/suggestions", nil),
		httptest.NewRequest(http.MethodDelete, "https://social.example/api/v1/suggestions/123", nil),
	} {
		path := request.Method + " " + request.URL.Path
		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusUnauthorized, recorder.Code, path)
		require.JSONEq(t, `{"error":"The access token is invalid"}`, recorder.Body.String(), path)
	}
}

// TestRoutes_CollectionsAndStarterPacksAnswerHere confirms that Emissary's own handlers answer Mastodon's
// Collections reads and Emissary's starter packs, never toot-echo's (whose Collection cannot write null)
func TestRoutes_CollectionsAndStarterPacksAnswerHere(t *testing.T) {

	// The toot API leaves both Collections reads unset, so toot-echo registers nothing at those paths
	require.Nil(t, handler.Mastodon(nil).GetCollection)
	require.Nil(t, handler.Mastodon(nil).GetAccount_Collections)

	e := makeTestRoutes()

	names := make(map[string]string)

	for _, registered := range e.Routes() {
		names[registered.Method+" "+registered.Path] = registered.Name
	}

	require.Contains(t, names["GET /api/v1/collections/:id"], "handler/mastodon.GetCollectionHandler.")
	require.Contains(t, names["HEAD /api/v1/collections/:id"], "handler/mastodon.GetCollectionHandler.")
	require.Contains(t, names["GET /api/v1/accounts/:id/collections"], "handler/mastodon.GetAccountCollectionsHandler.")
	require.Contains(t, names["GET /api/v1/emissary/starter_packs"], "handler/mastodon.GetStarterPacks.")
	require.Contains(t, names["HEAD /api/v1/emissary/starter_packs"], "handler/mastodon.GetStarterPacks.")

	// Starter packs are a User's own, so a request with no Bearer token is refused before the (nil) Factory is
	// touched
	e.HTTPErrorHandler = errorHandler

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "https://social.example/api/v1/emissary/starter_packs", nil))
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.JSONEq(t, `{"error":"The access token is invalid"}`, recorder.Body.String())

	// A Collections read with a malformed token is refused too
	request := httptest.NewRequest(http.MethodGet, "https://social.example/api/v1/collections/abc", nil)
	request.Header.Set("Authorization", "Basic abc")
	recorder = httptest.NewRecorder()
	e.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
}

// TestRoutes_SavedCollections confirms the routes for saving a Collection exist, and that each refuses a request
// with no Bearer token before the (nil) Factory is touched
func TestRoutes_SavedCollections(t *testing.T) {

	e := makeTestRoutes()

	names := make(map[string]string)

	for _, registered := range e.Routes() {
		names[registered.Method+" "+registered.Path] = registered.Name
	}

	require.Contains(t, names["POST /api/v1/emissary/collections/:id/save"], "handler/mastodon.PostSaveCollection.")
	require.Contains(t, names["POST /api/v1/emissary/collections/:id/unsave"], "handler/mastodon.PostUnsaveCollection.")
	require.Contains(t, names["GET /api/v1/emissary/saved_collections"], "handler/mastodon.GetSavedCollections.")
	require.Contains(t, names["HEAD /api/v1/emissary/saved_collections"], "handler/mastodon.GetSavedCollections.")
	require.Contains(t, names["GET /api/v1/emissary/timelines/home"], "handler/mastodon.GetEmissaryTimeline_Home.")
	require.Contains(t, names["HEAD /api/v1/emissary/timelines/home"], "handler/mastodon.GetEmissaryTimeline_Home.")
	require.Contains(t, names["GET /api/v1/emissary/timelines/for_you"], "handler/mastodon.GetEmissaryTimeline_ForYou.")
	require.Contains(t, names["HEAD /api/v1/emissary/timelines/for_you"], "handler/mastodon.GetEmissaryTimeline_ForYou.")

	e.HTTPErrorHandler = errorHandler

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "https://social.example/api/v1/emissary/collections/abc/save", nil),
		httptest.NewRequest(http.MethodPost, "https://social.example/api/v1/emissary/collections/abc/unsave", nil),
		httptest.NewRequest(http.MethodGet, "https://social.example/api/v1/emissary/saved_collections", nil),
		httptest.NewRequest(http.MethodGet, "https://social.example/api/v1/emissary/timelines/home", nil),
		httptest.NewRequest(http.MethodGet, "https://social.example/api/v1/emissary/timelines/for_you", nil),
	} {
		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusUnauthorized, recorder.Code, request.URL.Path)
		require.JSONEq(t, `{"error":"The access token is invalid"}`, recorder.Body.String(), request.URL.Path)
	}
}

// TestRoutes_Credits confirms the credits routes exist for GET and HEAD
func TestRoutes_Credits(t *testing.T) {

	e := makeTestRoutes()

	names := make(map[string]string)

	for _, registered := range e.Routes() {
		names[registered.Method+" "+registered.Path] = registered.Name
	}

	require.Contains(t, names["GET /api/v1/emissary/credits"], "handler/mastodon.GetCredits.")
	require.Contains(t, names["HEAD /api/v1/emissary/credits"], "handler/mastodon.GetCredits.")
}
