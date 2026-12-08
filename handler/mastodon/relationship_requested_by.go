package mastodon

import (
	"bytes"
	"encoding/json"
	"mime"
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

// maxRelationshipIDs is how many account ids one request is looked at for. Mastodon caps the same list at 40.
const maxRelationshipIDs = 40

// maxRelationshipBody is the most response the middleware will hold back to rewrite. A bigger answer is sent
// as the handler wrote it.
const maxRelationshipBody = 1 << 20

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

			// toot-echo's handler does a database lookup for every id in the list, so cut it down before it runs
			if ctx.Path() == route.GetAccount_Relationships {
				limitRelationshipIDs(request)
			}

			// Let the handler answer into a buffer
			response := ctx.Response()
			original := response.Writer
			buffer := &bufferedResponse{target: original}
			response.Writer = buffer

			err := next(ctx)
			response.Writer = original

			body := buffer.body.Bytes()

			// RULE: Only a successful JSON answer that fit in the buffer is changed. Authorizing again is safe:
			// toot-echo already accepted this token. (toot-echo does not leave the result in the Echo context,
			// so there is nothing to reuse and this stays a second token check.)
			if (err == nil) && buffer.holding() && (buffer.status == http.StatusOK) {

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

	// Collect the IDs the client used: the response echoes them, so they identify each account.
	// Only the first maxRelationshipIDs distinct ones are looked up; any others get requested_by false.
	ids := make([]string, 0, len(entities))
	seen := make(map[string]struct{}, len(entities))

	for _, entity := range entities {
		var id string

		if json.Unmarshal(entity["id"], &id) != nil || id == "" {
			continue
		}

		if _, duplicate := seen[id]; duplicate {
			continue
		}

		if len(ids) == maxRelationshipIDs {
			break
		}

		seen[id] = struct{}{}
		ids = append(ids, id)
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

// limitRelationshipIDs trims the `id[]` query values to the first maxRelationshipIDs distinct ones, in order,
// so neither toot-echo's handler nor the lookup here does work for an unbounded list.
func limitRelationshipIDs(request *http.Request) {

	query := request.URL.Query()
	values := query["id[]"]

	if len(values) == 0 {
		return
	}

	kept := make([]string, 0, min(len(values), maxRelationshipIDs))
	seen := make(map[string]struct{}, len(values))

	for _, value := range values {

		if _, duplicate := seen[value]; duplicate {
			continue
		}

		if len(kept) == maxRelationshipIDs {
			break
		}

		seen[value] = struct{}{}
		kept = append(kept, value)
	}

	if len(kept) == len(values) {
		return
	}

	query["id[]"] = kept
	request.URL.RawQuery = query.Encode()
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

// bufferedResponse holds an answer back so its body can be changed before it is sent. It only holds a 200
// JSON answer. Anything else, or a body past maxRelationshipBody, is handed straight through unchanged.
type bufferedResponse struct {
	target http.ResponseWriter
	status int
	mode   bufferMode
	body   bytes.Buffer
}

type bufferMode int

const (
	bufferUndecided bufferMode = iota
	bufferHolding
	bufferPassing
)

// holding is true while the whole answer is still in the buffer
func (buffer *bufferedResponse) holding() bool {
	return buffer.mode == bufferHolding
}

func (buffer *bufferedResponse) Header() http.Header {
	return buffer.target.Header()
}

// decide picks, once, whether to hold this answer or let it through
func (buffer *bufferedResponse) decide(status int) {

	if buffer.mode != bufferUndecided {
		return
	}

	buffer.status = status

	if (status == http.StatusOK) && isJSON(buffer.target.Header().Get("Content-Type")) {
		buffer.mode = bufferHolding
		return
	}

	buffer.mode = bufferPassing
	buffer.target.WriteHeader(status)
}

func (buffer *bufferedResponse) WriteHeader(status int) {
	if buffer.mode == bufferUndecided {
		buffer.decide(status)
	}
}

func (buffer *bufferedResponse) Write(data []byte) (int, error) {

	buffer.decide(http.StatusOK)

	if buffer.mode == bufferPassing {
		return buffer.target.Write(data)
	}

	// Too big to rewrite: send what is held so far, then let the rest through as it comes
	if buffer.body.Len()+len(data) > maxRelationshipBody {
		buffer.mode = bufferPassing
		buffer.target.WriteHeader(buffer.status)

		if _, err := buffer.target.Write(buffer.body.Bytes()); err != nil {
			return 0, err
		}

		buffer.body = bytes.Buffer{}
		return buffer.target.Write(data)
	}

	return buffer.body.Write(data)
}

// flush sends the held answer, with body in place of what was written.  Nothing is sent when the answer
// already went through or the handler wrote nothing.
func (buffer *bufferedResponse) flush(response *echo.Response, body []byte) error {

	if !buffer.holding() {
		return nil
	}

	response.Size = int64(len(body))
	buffer.target.WriteHeader(buffer.status)
	_, err := buffer.target.Write(body)
	return err
}

// isJSON is true for application/json, with or without parameters such as charset
func isJSON(contentType string) bool {
	mediaType, _, err := mime.ParseMediaType(contentType)
	return (err == nil) && (mediaType == "application/json")
}
