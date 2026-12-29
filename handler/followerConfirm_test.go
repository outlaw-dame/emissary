package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/internal/testserver"
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// followerConfirmRoutes is a real domain with the profile routes that server.go registers and the shipped
// templates loaded, so the follower-confirm link in the confirmation email runs its real pipeline
type followerConfirmRoutes struct {
	echo *echo.Echo
	test testserver.Server
	user model.User
}

func newFollowerConfirmRoutes(t *testing.T) followerConfirmRoutes {

	t.Helper()

	test := testserver.New(t, "followerconfirm", nil)

	for _, name := range []string{"global", "default"} {
		folder := "../_embed/templates/theme-" + name
		definition, err := os.ReadFile(folder + "/theme.hjson")
		require.NoError(t, err)
		require.NoError(t, test.Domain.Theme().Add(name, os.DirFS(folder), definition))
	}
	test.Domain.Theme().Publish()

	test.Domain.Template().Refresh(sliceof.Object[mapof.String]{{"adapter": "FILE", "location": "../_embed/templates"}}, false)

	session, cancel, err := test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	user := model.NewUser()
	user.Username = "alice"
	user.DisplayName = "Alice"
	user.EmailAddress = "alice@example.test"
	user.IsPublic = true
	require.NoError(t, test.Domain.User().Save(session, &user, "test"))

	e := echo.New()
	e.HTTPErrorHandler = func(err error, ctx echo.Context) {
		if ctx.Response().Committed {
			return
		}
		t.Logf("%s %s: %v", ctx.Request().Method, ctx.Request().URL.Path, derp.RootMessage(err))
		_ = ctx.NoContent(derp.ErrorCode(err))
	}
	e.GET("/@:userId/:action", WithUser(test.Server, GetOutbox))
	e.POST("/@:userId/:action", WithUser(test.Server, PostOutbox))

	return followerConfirmRoutes{echo: e, test: test, user: user}
}

// newFollower saves a PENDING email follower of Alice and returns the query string that the email links to
func (routes followerConfirmRoutes) newFollower(t *testing.T) (model.Follower, string) {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	follower := model.NewFollower()
	follower.ParentType = model.FollowerTypeUser
	follower.ParentID = routes.user.UserID
	follower.Method = model.FollowerMethodEmail
	follower.Actor.ProfileURL = "bob@example.test"
	follower.Actor.EmailAddress = "bob@example.test"
	follower.Data.SetString("secret", "s3cret-value")
	require.NoError(t, routes.test.Domain.Follower().Save(session, &follower, "test"))

	return follower, "?followerId=" + follower.FollowerID.Hex() + "&secret=s3cret-value"
}

func (routes followerConfirmRoutes) stateOf(t *testing.T, followerID primitive.ObjectID) string {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	follower := model.NewFollower()
	require.NoError(t, routes.test.Domain.Follower().LoadByID(session, routes.user.UserID, followerID, &follower))
	return follower.StateID
}

func (routes followerConfirmRoutes) do(method string, target string) *httptest.ResponseRecorder {

	request := httptest.NewRequest(method, target, nil)

	if method == http.MethodPost {
		request = httptest.NewRequest(method, target, strings.NewReader(url.Values{}.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Hx-Request", "true")
	}

	request.Host = routes.test.Hostname
	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)
	return recorder
}

// Opening the link in the confirmation email (a GET) shows a prompt and activates nothing, so a mail scanner
// or link preview cannot confirm a subscription.  The prompt's own POST is what activates it.
func TestFollowerConfirm_GetShowsPromptAndPostActivates(t *testing.T) {

	routes := newFollowerConfirmRoutes(t)
	follower, query := routes.newFollower(t)

	// Twice, because a prefetcher and then the person can both open the link
	for range 2 {
		response := routes.do(http.MethodGet, "/@alice/follower-confirm"+query)
		require.Equal(t, http.StatusOK, response.Code, response.Body.String())
		require.Contains(t, response.Body.String(), `hx-post="/@alice/follower-confirm`)
		require.Contains(t, response.Body.String(), `<form method="post" action="/@alice/follower-confirm`, "the button must work without htmx")
		require.Equal(t, model.FollowerStatePending, routes.stateOf(t, follower.FollowerID), "a GET must not confirm")
	}

	response := routes.do(http.MethodPost, "/@alice/follower-confirm"+query)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, model.FollowerStateActive, routes.stateOf(t, follower.FollowerID))
}

// A plain form post (no htmx header, as a browser without JavaScript sends it) activates the subscription too
func TestFollowerConfirm_PlainFormPostActivates(t *testing.T) {

	routes := newFollowerConfirmRoutes(t)
	follower, query := routes.newFollower(t)

	request := httptest.NewRequest(http.MethodPost, "/@alice/follower-confirm"+query, strings.NewReader(url.Values{}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Host = routes.test.Hostname
	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusOK, recorder.Code, recorder.Body.String())
	require.Contains(t, recorder.Body.String(), "You are subscribed")
	require.Equal(t, model.FollowerStateActive, routes.stateOf(t, follower.FollowerID))
}

// A POST with the wrong secret changes nothing
func TestFollowerConfirm_PostNeedsTheSecret(t *testing.T) {

	routes := newFollowerConfirmRoutes(t)
	follower, _ := routes.newFollower(t)

	response := routes.do(http.MethodPost, "/@alice/follower-confirm?followerId="+follower.FollowerID.Hex()+"&secret=wrong")
	require.GreaterOrEqual(t, response.Code, 400)
	require.Equal(t, model.FollowerStatePending, routes.stateOf(t, follower.FollowerID))
}
