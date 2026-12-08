package mastodon

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/route"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// requestedByRig serves one route through the middleware, with a stand-in token check and lookup
type requestedByRig struct {
	userID     primitive.ObjectID
	authFails  bool
	requested  map[string]bool
	lookedUpBy []primitive.ObjectID
	lookedUp   [][]string
	query      string
}

func (rig *requestedByRig) serve(t *testing.T, method string, routePath string, bearer bool, handler echo.HandlerFunc) *httptest.ResponseRecorder {

	t.Helper()

	authorize := func(*http.Request) (model.Authorization, error) {
		if rig.authFails {
			return model.Authorization{}, errors.New("bad token")
		}
		return model.Authorization{UserID: rig.userID}, nil
	}

	lookup := func(_ *http.Request, auth model.Authorization, ids []string) map[string]bool {
		rig.lookedUpBy = append(rig.lookedUpBy, auth.UserID)
		rig.lookedUp = append(rig.lookedUp, ids)

		// Answer only for the ids asked about, like the real lookup
		answer := make(map[string]bool, len(ids))
		for _, id := range ids {
			answer[id] = rig.requested[id]
		}
		return answer
	}

	e := echo.New()
	e.Add(method, routePath, handler, requestedBy(authorize, lookup))

	request := httptest.NewRequest(method, strings.NewReplacer(":id", "u_abc", ":account_id", "u_abc").Replace(routePath)+rig.query, nil)

	if bearer {
		request.Header.Set("Authorization", "Bearer token")
	}

	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)
	return recorder
}

func relationshipHandler(ctx echo.Context) error {
	ctx.Response().Header().Set("Access-Control-Allow-Origin", "*")
	return ctx.JSON(http.StatusOK, object.Relationship{ID: "u_abc"})
}

func TestRequestedBy_SingleRelationship(t *testing.T) {

	userID := primitive.NewObjectID()
	rig := &requestedByRig{userID: userID, requested: map[string]bool{"u_abc": true}}

	recorder := rig.serve(t, http.MethodPost, route.PostAccount_Follow, true, relationshipHandler)

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))

	var body map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Equal(t, true, body["requested_by"])
	require.Equal(t, "u_abc", body["id"])

	// The lookup is made for the token's user, and for the account the response names
	require.Equal(t, []primitive.ObjectID{userID}, rig.lookedUpBy)
	require.Equal(t, [][]string{{"u_abc"}}, rig.lookedUp)
}

func TestRequestedBy_ListKeepsEachAccountApart(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID(), requested: map[string]bool{"b": true}}

	recorder := rig.serve(t, http.MethodGet, route.GetAccount_Relationships, true, func(ctx echo.Context) error {
		return ctx.JSON(http.StatusOK, []object.Relationship{{ID: "a"}, {ID: "b"}})
	})

	var body []map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Len(t, body, 2)
	require.Equal(t, false, body[0]["requested_by"])
	require.Equal(t, true, body[1]["requested_by"])
	require.Equal(t, [][]string{{"a", "b"}}, rig.lookedUp)
}

func TestRequestedBy_EmptyListStaysAList(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID()}

	recorder := rig.serve(t, http.MethodGet, route.GetAccount_Relationships, true, func(ctx echo.Context) error {
		return ctx.JSON(http.StatusOK, []object.Relationship{})
	})

	require.JSONEq(t, "[]", recorder.Body.String())
}

func TestRequestedBy_LeavesOtherAnswersAlone(t *testing.T) {

	original := `{"id":"u_abc","note":"hi"}`

	tests := []struct {
		name      string
		method    string
		route     string
		bearer    bool
		authFails bool
		status    int
		body      string
	}{
		{name: "other route", method: http.MethodPost, route: "/api/v1/accounts/:id/other", bearer: true, status: 200, body: original},
		{name: "wrong method", method: http.MethodPut, route: route.PostAccount_Follow, bearer: true, status: 200, body: original},
		{name: "no bearer token", method: http.MethodPost, route: route.PostAccount_Follow, bearer: false, status: 200, body: original},
		{name: "token that does not check out", method: http.MethodPost, route: route.PostAccount_Follow, bearer: true, authFails: true, status: 200, body: original},
		{name: "error status", method: http.MethodPost, route: route.PostAccount_Follow, bearer: true, status: 404, body: original},
		{name: "not JSON", method: http.MethodPost, route: route.PostAccount_Follow, bearer: true, status: 200, body: "plain text"},
		{name: "JSON scalar", method: http.MethodPost, route: route.PostAccount_Follow, bearer: true, status: 200, body: "42"},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {

			rig := &requestedByRig{userID: primitive.NewObjectID(), authFails: test.authFails, requested: map[string]bool{"u_abc": true}}

			recorder := rig.serve(t, test.method, test.route, test.bearer, func(ctx echo.Context) error {
				return ctx.String(test.status, test.body)
			})

			require.Equal(t, test.status, recorder.Code)
			require.Equal(t, test.body, recorder.Body.String())
			require.Empty(t, rig.lookedUp)
		})
	}
}

func TestRequestedBy_PassesHandlerErrorsThrough(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID()}

	e := echo.New()
	e.POST(route.PostAccount_Follow, func(ctx echo.Context) error {
		return echo.NewHTTPError(http.StatusUnprocessableEntity, "nope")
	}, requestedBy(func(*http.Request) (model.Authorization, error) {
		return model.Authorization{UserID: rig.userID}, nil
	}, func(*http.Request, model.Authorization, []string) map[string]bool {
		t.Fatal("lookup must not run for a failed request")
		return nil
	}))

	request := httptest.NewRequest(http.MethodPost, "/api/v1/accounts/x/follow", nil)
	request.Header.Set("Authorization", "Bearer token")
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)

	require.Equal(t, http.StatusUnprocessableEntity, recorder.Code)
}

func TestRequestedBy_ApplicationTokenWithNoUser(t *testing.T) {

	rig := &requestedByRig{} // zero UserID

	recorder := rig.serve(t, http.MethodPost, route.PostAccount_Follow, true, relationshipHandler)

	require.NotContains(t, recorder.Body.String(), "requested_by")
	require.Empty(t, rig.lookedUp)
}

func TestRelationshipRoutes_CoverEveryRelationshipEndpoint(t *testing.T) {

	for _, path := range []string{
		route.GetAccount_Relationships, route.PostAccount_Follow, route.PostAccount_Unfollow,
		route.PostAccount_RemoveFromFollowers, route.PostAccount_Block, route.PostAccount_Unblock,
		route.PostAccount_Mute, route.PostAccount_Unmute, route.PostAccount_Pin, route.PostAccount_Unpin,
		route.PostAccount_Note, route.PostFollowRequest_Authorize, route.PostFollowRequest_Reject,
	} {
		require.Contains(t, relationshipRoutes, path)
	}

	// Every endpoint that toot declares as returning a Relationship has a route in the map, so a new one
	// in a later toot release fails here until it is added
	relationship := reflect.TypeOf(object.Relationship{})
	declared := 0

	for _, field := range reflect.VisibleFields(reflect.TypeOf(toot.API[model.Authorization]{})) {

		if field.Type.Kind() != reflect.Func || field.Type.NumOut() == 0 {
			continue
		}

		result := field.Type.Out(0)

		if result == relationship || (result.Kind() == reflect.Slice && result.Elem() == relationship) {
			declared++
		}
	}

	require.Equal(t, declared, len(relationshipRoutes))
}

// TestRequestedByAccounts runs the lookup against a real domain: only the signed-in user's own Follower rows
// count, and only a pending ActivityPub request is a request
func TestRequestedByAccounts(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	save := func(parent model.Authorization, actorURL string, method string, state string) {
		follower := model.NewFollower()
		follower.ParentType = model.FollowerTypeUser
		follower.ParentID = parent.UserID
		follower.Method = method
		follower.StateID = state
		follower.Actor = model.PersonLink{ProfileURL: actorURL}
		require.NoError(t, test.domain.Follower().Save(session, &follower, "test"))
	}

	const (
		askedAlice = "https://remote.example/users/asked-alice"
		askedBob   = "https://remote.example/users/asked-bob"
		accepted   = "https://remote.example/users/accepted"
		emailOnly  = "https://remote.example/users/email"
		stranger   = "https://remote.example/users/stranger"
	)

	save(alice, askedAlice, model.FollowerMethodActivityPub, model.FollowerStatePending)
	save(bob, askedBob, model.FollowerMethodActivityPub, model.FollowerStatePending)
	save(alice, accepted, model.FollowerMethodActivityPub, model.FollowerStateActive)
	save(alice, emailOnly, model.FollowerMethodEmail, model.FollowerStatePending)

	ids := []string{askedAlice, askedBob, accepted, emailOnly, stranger, "not an account"}

	forAlice := requestedByAccounts(test.domain, session, alice.UserID, ids)
	require.Equal(t, map[string]bool{askedAlice: true, askedBob: false, accepted: false, emailOnly: false, stranger: false}, forAlice)

	// Bob asking about Alice's requester learns nothing: his own rows are the only ones consulted
	forBob := requestedByAccounts(test.domain, session, bob.UserID, ids)
	require.Equal(t, map[string]bool{askedAlice: false, askedBob: true, accepted: false, emailOnly: false, stranger: false}, forBob)

	// No user (an application token) reads nothing
	require.NotContains(t, requestedByAccounts(test.domain, session, primitive.NilObjectID, ids), "x")
	for _, requested := range requestedByAccounts(test.domain, session, primitive.NilObjectID, ids) {
		require.False(t, requested)
	}

	// followed_by still means an active follower, and a pending request is not one
	require.True(t, buildRelationship(test.domain, session, alice, accepted).FollowedBy)
	require.False(t, buildRelationship(test.domain, session, alice, askedAlice).FollowedBy)
	require.False(t, buildRelationship(test.domain, session, bob, accepted).FollowedBy)
}

// numberedIDs makes ids "a0", "a1", ... "a<count-1>"
func numberedIDs(count int) []string {
	ids := make([]string, count)
	for i := range ids {
		ids[i] = fmt.Sprintf("a%d", i)
	}
	return ids
}

func TestRequestedBy_CapsTheIDsHandedToTheHandler(t *testing.T) {

	// 60 ids with every one repeated once: 120 values, 60 distinct, only the first 40 should get through
	values := url.Values{}
	for _, id := range numberedIDs(60) {
		values.Add("id[]", id)
		values.Add("id[]", id)
	}

	rig := &requestedByRig{userID: primitive.NewObjectID(), query: "?" + values.Encode()}
	var seen []string

	rig.serve(t, http.MethodGet, route.GetAccount_Relationships, true, func(ctx echo.Context) error {
		seen = ctx.QueryParams()["id[]"]
		return ctx.JSON(http.StatusOK, []object.Relationship{})
	})

	require.Equal(t, numberedIDs(40), seen)
}

func TestRequestedBy_ShortListIsLeftAsSent(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID(), query: "?id[]=b&id[]=a&other=1"}
	var seen url.Values

	rig.serve(t, http.MethodGet, route.GetAccount_Relationships, true, func(ctx echo.Context) error {
		seen = ctx.QueryParams()
		return ctx.JSON(http.StatusOK, []object.Relationship{})
	})

	require.Equal(t, []string{"b", "a"}, seen["id[]"])
	require.Equal(t, "1", seen.Get("other"))
}

func TestRequestedBy_LooksUpAtMostTheCapAndDedupes(t *testing.T) {

	// A handler that ignores the query and answers for 60 accounts (the first repeated), account 45 pending
	rig := &requestedByRig{userID: primitive.NewObjectID(), requested: map[string]bool{"a1": true, "a45": true}}

	recorder := rig.serve(t, http.MethodGet, route.GetAccount_Relationships, true, func(ctx echo.Context) error {
		list := []object.Relationship{{ID: "a0"}}

		for _, id := range numberedIDs(60) {
			list = append(list, object.Relationship{ID: id})
		}

		return ctx.JSON(http.StatusOK, list)
	})

	require.Len(t, rig.lookedUp, 1)
	require.Equal(t, numberedIDs(40), rig.lookedUp[0])

	var body []map[string]any
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &body))
	require.Len(t, body, 61)
	require.Equal(t, true, body[2]["requested_by"])   // a1
	require.Equal(t, false, body[46]["requested_by"]) // a45 is past the cap, so it is reported false
}

func TestRequestedBy_JSONWithCharsetIsStillRewritten(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID(), requested: map[string]bool{"u_abc": true}}

	recorder := rig.serve(t, http.MethodPost, route.PostAccount_Follow, true, func(ctx echo.Context) error {
		return ctx.Blob(http.StatusOK, "application/json; charset=utf-8", []byte(`{"id":"u_abc"}`))
	})

	require.JSONEq(t, `{"id":"u_abc","requested_by":true}`, recorder.Body.String())
}

func TestRequestedBy_NonJSONContentTypeIsUntouched(t *testing.T) {

	for _, contentType := range []string{"text/plain", "text/html", "application/xml", "application/jsonp", ""} {
		t.Run(contentType, func(t *testing.T) {

			rig := &requestedByRig{userID: primitive.NewObjectID(), requested: map[string]bool{"u_abc": true}}
			original := `{"id":"u_abc"}`

			recorder := rig.serve(t, http.MethodPost, route.PostAccount_Follow, true, func(ctx echo.Context) error {
				if contentType != "" {
					ctx.Response().Header().Set("Content-Type", contentType)
				}
				ctx.Response().Header().Set("X-Kept", "yes")
				ctx.Response().WriteHeader(http.StatusOK)
				_, err := ctx.Response().Write([]byte(original))
				return err
			})

			require.Equal(t, http.StatusOK, recorder.Code)
			require.Equal(t, original, recorder.Body.String())
			require.Equal(t, "yes", recorder.Header().Get("X-Kept"))
			require.Empty(t, rig.lookedUp)
		})
	}
}

func TestRequestedBy_OversizedBodyIsSentWhole(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID(), requested: map[string]bool{"u_abc": true}}

	// A valid Relationship whose note is a little over the limit, written in pieces
	original := `{"id":"u_abc","note":"` + strings.Repeat("x", maxRelationshipBody+10) + `"}`

	recorder := rig.serve(t, http.MethodPost, route.PostAccount_Follow, true, func(ctx echo.Context) error {
		ctx.Response().Header().Set("Content-Type", "application/json")
		ctx.Response().Header().Set("Content-Length", fmt.Sprint(len(original)))
		ctx.Response().Header().Set("X-Kept", "yes")
		ctx.Response().WriteHeader(http.StatusOK)

		for start := 0; start < len(original); start += 100_000 {
			if _, err := ctx.Response().Write([]byte(original[start:min(start+100_000, len(original))])); err != nil {
				return err
			}
		}
		return nil
	})

	require.Equal(t, http.StatusOK, recorder.Code)
	require.Equal(t, len(original), recorder.Body.Len())
	require.True(t, original == recorder.Body.String(), "body was changed")
	require.Equal(t, fmt.Sprint(len(original)), recorder.Header().Get("Content-Length"))
	require.Equal(t, "yes", recorder.Header().Get("X-Kept"))
	require.Empty(t, rig.lookedUp)
}

func TestRequestedBy_BodyAtTheLimitIsStillRewritten(t *testing.T) {

	rig := &requestedByRig{userID: primitive.NewObjectID(), requested: map[string]bool{"u_abc": true}}
	prefix, suffix := `{"id":"u_abc","note":"`, `"}`
	original := prefix + strings.Repeat("x", maxRelationshipBody-len(prefix)-len(suffix)) + suffix
	require.Equal(t, maxRelationshipBody, len(original))

	recorder := rig.serve(t, http.MethodPost, route.PostAccount_Follow, true, func(ctx echo.Context) error {
		return ctx.JSONBlob(http.StatusOK, []byte(original))
	})

	require.Contains(t, recorder.Body.String(), `"requested_by":true`)
}
