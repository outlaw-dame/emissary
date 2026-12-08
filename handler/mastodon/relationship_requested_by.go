package mastodon

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/toot/route"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// relationshipRoutes lists every route whose answer is a Relationship (or a list of them), keyed by the
// route pattern Echo matched, so requested_by is added in one place instead of in each handler.
var relationshipRoutes = map[string]string{
	route.GetAccount_Relationships:        http.MethodGet,
	route.PostAccount_Follow:              http.MethodPost,
	route.PostAccount_Unfollow:            http.MethodPost,
	route.PostAccount_RemoveFromFollowers: http.MethodPost,
	route.PostAccount_Block:               http.MethodPost,
	route.PostAccount_Unblock:             http.MethodPost,
	route.PostAccount_Mute:                http.MethodPost,
	route.PostAccount_Unmute:              http.MethodPost,
	route.PostAccount_Pin:                 http.MethodPost,
	route.PostAccount_Unpin:               http.MethodPost,
	route.PostAccount_Note:                http.MethodPost,
	route.PostFollowRequest_Authorize:     http.MethodPost,
	route.PostFollowRequest_Reject:        http.MethodPost,
}

// RequestedBy adds Mastodon's `requested_by` flag to every Relationship the API returns.  toot's Relationship
// has no field for it (v0.12.2 is the newest checked) and every handler's return type is fixed to that struct,
// so this runs as Echo middleware around toot-echo's handler: it lets the handler answer, then adds the flag
// to the JSON body.  On any other route, a failed request, or an answer it cannot read, it changes nothing.
//
// The flag is true when the account has a pending follow request to the signed-in user.  It reads only the
// signed-in user's own Follower rows (the token decides whose, never the request), so one user's request
// never reaches another's answer.
func RequestedBy(serverFactory *server.Factory) echo.MiddlewareFunc {

	authorize := func(request *http.Request) (model.Authorization, error) {
		return Authorizer(serverFactory)(request)
	}

	lookup := func(request *http.Request, auth model.Authorization, ids []string) map[string]bool {

		const location = "handler.mastodon.RequestedBy"

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(request), location)

		if err != nil {
			derp.Report(err)
			return nil
		}

		defer cancel()
		return requestedByAccounts(factory, session, auth.UserID, ids)
	}

	return requestedBy(authorize, lookup)
}

// requestedBy is RequestedBy with the token check and the lookup passed in, so the rewriting is tested
// without a database.  lookup answers, for each account ID the response names, whether it has asked to follow.
func requestedBy(authorize func(*http.Request) (model.Authorization, error), lookup func(*http.Request, model.Authorization, []string) map[string]bool) echo.MiddlewareFunc {

	return func(next echo.HandlerFunc) echo.HandlerFunc {

		return func(ctx echo.Context) error {

			request := ctx.Request()

			// RULE: Match the route Echo chose, never the raw path, so this runs exactly when toot-echo's handler does
			if method, ok := relationshipRoutes[ctx.Path()]; !ok || (method != request.Method) {
				return next(ctx)
			}

			// A request with no Bearer token is refused by toot-echo, so there is nothing to add
			if !strings.HasPrefix(strings.ToLower(request.Header.Get("Authorization")), "bearer ") {
				return next(ctx)
			}

			// Let the handler answer into a buffer
			response := ctx.Response()
			original := response.Writer
			buffer := &bufferedResponse{target: original}
			response.Writer = buffer

			err := next(ctx)
			response.Writer = original

			body := buffer.body.Bytes()

			// RULE: Only a successful answer is changed. Authorizing again is safe: toot-echo already accepted this token.
			if (err == nil) && (buffer.status == http.StatusOK) {

				if auth, authErr := authorize(request); (authErr == nil) && !auth.UserID.IsZero() {

					if changed, ok := addRequestedBy(body, func(ids []string) map[string]bool { return lookup(request, auth, ids) }); ok {
						body = changed
						original.Header().Del("Content-Length")
					}
				}
			}

			if flushErr := buffer.flush(response, body); flushErr != nil {
				derp.Report(flushErr)
			}

			return err
		}
	}
}

// addRequestedBy sets `requested_by` on a Relationship object, or on each one in an array. It returns false
// (and the caller keeps the original body) for anything else, including a body that is not valid JSON.
func addRequestedBy(body []byte, lookup func(ids []string) map[string]bool) ([]byte, bool) {

	trimmed := bytes.TrimSpace(body)

	if len(trimmed) == 0 {
		return nil, false
	}

	var entities []map[string]json.RawMessage
	isList := trimmed[0] == '['

	if isList {
		if err := json.Unmarshal(trimmed, &entities); err != nil {
			return nil, false
		}
	} else {
		var entity map[string]json.RawMessage

		if err := json.Unmarshal(trimmed, &entity); err != nil {
			return nil, false
		}

		entities = []map[string]json.RawMessage{entity}
	}

	// Collect the IDs the client used: the response echoes them, so they identify each account
	ids := make([]string, 0, len(entities))

	for _, entity := range entities {
		var id string
		if json.Unmarshal(entity["id"], &id) == nil && id != "" {
			ids = append(ids, id)
		}
	}

	requested := lookup(ids)

	for _, entity := range entities {
		var id string
		_ = json.Unmarshal(entity["id"], &id)

		if requested[id] {
			entity["requested_by"] = json.RawMessage("true")
		} else {
			entity["requested_by"] = json.RawMessage("false")
		}
	}

	var result []byte
	var err error

	if isList {
		result, err = json.Marshal(entities)
	} else {
		result, err = json.Marshal(entities[0])
	}

	if err != nil {
		return nil, false
	}

	return result, true
}

// requestedByAccounts returns the account IDs (as the client wrote them) that have a pending follow request
// to userID.  Every lookup is scoped to userID's own Follower rows.
func requestedByAccounts(factory *service.Factory, session data.Session, userID primitive.ObjectID, ids []string) map[string]bool {

	result := make(map[string]bool, len(ids))

	for _, id := range ids {

		accountURL, err := resolveAccountURL(factory, session, id)

		if err != nil {
			continue
		}

		follower, found := loadFollowerOf(factory, session, userID, accountURL)
		result[id] = found && follower.StateID == model.FollowerStatePending && follower.Method == model.FollowerMethodActivityPub
	}

	return result
}

// loadFollowerOf loads the Follower row that an account has on userID's own profile. The second value is
// false when there is none (or on a database error, which is reported), the same answer buildRelationship has always given.
func loadFollowerOf(factory *service.Factory, session data.Session, userID primitive.ObjectID, accountURL string) (model.Follower, bool) {

	follower := model.NewFollower()

	if err := factory.Follower().LoadByActor(session, userID, accountURL, &follower); err != nil {

		if !derp.IsNotFound(err) {
			derp.Report(derp.Wrap(err, "handler.mastodon.loadFollowerOf", "Loading Follower", accountURL))
		}

		return follower, false
	}

	return follower, true
}

// bufferedResponse holds an answer back so its body can be changed before it is sent
type bufferedResponse struct {
	target http.ResponseWriter
	status int
	body   bytes.Buffer
}

func (buffer *bufferedResponse) Header() http.Header {
	return buffer.target.Header()
}

func (buffer *bufferedResponse) WriteHeader(status int) {
	if buffer.status == 0 {
		buffer.status = status
	}
}

func (buffer *bufferedResponse) Write(data []byte) (int, error) {
	if buffer.status == 0 {
		buffer.status = http.StatusOK
	}
	return buffer.body.Write(data)
}

// flush sends the held answer, with body in place of what was written.  Nothing is sent when the handler wrote nothing.
func (buffer *bufferedResponse) flush(response *echo.Response, body []byte) error {

	if buffer.status == 0 {
		return nil
	}

	response.Size = int64(len(body))
	buffer.target.WriteHeader(buffer.status)
	_, err := buffer.target.Write(body)
	return err
}
