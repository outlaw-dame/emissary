package handler

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

//////////////////////////////////////////
// Object SSE Handlers
//////////////////////////////////////////

// ServerSentEvent_Object_ImportProgress streams "import progress" events for a single Import owned by the signed-in User
func ServerSentEvent_Object_ImportProgress(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.ServerSentEvent_Object_ImportProgress"

	// Parse the ImportID from the URL
	importID, err := primitive.ObjectIDFromHex(ctx.Param("objectId"))
	if err != nil {
		return derp.NotFound(location, "Invalid ObjectID", "ObjectID must be a valid ObjectID")
	}

	// RULE: The Import must belong to the signed-in User (LoadByID scopes the query to the owner)
	importRecord := model.NewImport()
	if err := factory.Import().LoadByID(session, user.UserID, importID, &importRecord); err != nil {
		return derp.Wrap(err, location, "Import not found", derp.WithNotFound())
	}

	// Stream progress events for this Import
	return serverSentEvent(ctx, factory, importRecord.ImportID, realtime.TopicImportProgress)
}

//////////////////////////////////////////
// Stream SSE Handlers
//////////////////////////////////////////

// ServerSentEvent_Stream streams every realtime topic for a Stream
func ServerSentEvent_Stream(ctx *steranko.Context, factory *service.Factory, _ data.Session, stream *model.Stream) error {
	return serverSentEvent(ctx, factory, stream.StreamID, realtime.TopicAll)
}

// ServerSentEvent_Stream_ChildUpdated streams "child updated" events for a Stream
func ServerSentEvent_Stream_ChildUpdated(ctx *steranko.Context, factory *service.Factory, _ data.Session, stream *model.Stream) error {
	return serverSentEvent(ctx, factory, stream.StreamID, realtime.TopicChildUpdated)
}

// ServerSentEvent_Stream_NewReplies streams "new replies" events for a Stream
func ServerSentEvent_Stream_NewReplies(ctx *steranko.Context, factory *service.Factory, _ data.Session, stream *model.Stream) error {
	return serverSentEvent(ctx, factory, stream.StreamID, realtime.TopicNewReplies)
}

// ServerSentEvent_Stream_StreamSourceUpdated streams "stream source updated" events for a Stream
func ServerSentEvent_Stream_StreamSourceUpdated(ctx *steranko.Context, factory *service.Factory, _ data.Session, stream *model.Stream) error {
	return serverSentEvent(ctx, factory, stream.StreamID, realtime.TopicStreamSourceUpdated)
}

// ServerSentEvent_Stream_Updated streams "updated" events for a Stream
func ServerSentEvent_Stream_Updated(ctx *steranko.Context, factory *service.Factory, _ data.Session, stream *model.Stream) error {
	return serverSentEvent(ctx, factory, stream.StreamID, realtime.TopicUpdated)
}

//////////////////////////////////////////
// "Me" SSE Handlers
//////////////////////////////////////////

// ServerSentEvent_Me streams every realtime topic for the signed-in User
func ServerSentEvent_Me(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicAll)
}

// ServerSentEvent_Me_FollowingUpdated streams "following updated" events for the signed-in User
func ServerSentEvent_Me_FollowingUpdated(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicFollowingUpdated)
}

// ServerSentEvent_Me_Inbox streams inbox-activity events for the signed-in User
func ServerSentEvent_Me_Inbox(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicInboxActivity)
}

// ServerSentEvent_Me_Notifications streams notification events for the signed-in User
func ServerSentEvent_Me_Notifications(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicNotification)
}

// ServerSentEvent_Me_Inbox_DirectMessage streams direct-message events for the signed-in User
func ServerSentEvent_Me_Inbox_DirectMessage(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicInboxActivity_DirectMessage)
}

// ServerSentEvent_Me_Inbox_DirectMessage_MLS streams MLS-encrypted direct-message events for the signed-in User
func ServerSentEvent_Me_Inbox_DirectMessage_MLS(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicInboxActivity_DirectMessage_MLS)
}

// ServerSentEvent_Me_Updated streams "updated" events for the signed-in User
func ServerSentEvent_Me_Updated(ctx *steranko.Context, factory *service.Factory, _ data.Session, user *model.User) error {
	return serverSentEvent(ctx, factory, user.UserID, realtime.TopicUpdated)
}

// Limits on the browser SSE routes.  Every open connection holds a file descriptor, a goroutine and a
// broker client, so each is capped per owner and across the whole server.  The counts are in memory, like
// the broker, so they are per server.
const (

	// maxSSEPerUser is how many SSE connections one signed-in User may hold open at once, across every
	// /@me/sse route and import-progress.  A page opens a handful of them (the navigation, inbox and
	// notification widgets each connect on their own), and a person may have a few tabs open, so 64 is
	// several tabs of several connections each, with room to spare.
	maxSSEPerUser = 64

	// maxSSEUsers is the most SSE connections signed-in Users may hold together.  It keeps the process
	// well under its file descriptor limit even if many accounts are open at once.
	maxSSEUsers = 10000

	// maxSSEPerVisitor is how many SSE connections one anonymous client IP may hold open at once on public
	// Streams.  Several people can share an address (an office or a mobile carrier), so it is more than one
	// page needs, but far below what one script could open.
	maxSSEPerVisitor = 20

	// maxSSEVisitors is the most SSE connections anonymous visitors may hold together.  It is lower than
	// maxSSEUsers so that a crowd of anonymous visitors, or one spread over many addresses, cannot use up
	// the room that signed-in Users need.
	maxSSEVisitors = 2000

	// sseRetryAfter is the number of seconds a refused connection is told to wait.  The htmx SSE extension
	// also backs off by itself, so this only needs to be long enough not to invite a tight loop.
	sseRetryAfter = 15

	// sseOwnerName is the shared name every SSE route counts under, so the cap covers all of a User's routes
	sseOwnerName = "sse"
)

var (
	// sseUsers counts open SSE connections for signed-in Users, keyed by User ID
	sseUsers = newLiveStreams(maxSSEPerUser, maxSSEUsers)

	// sseVisitors counts open SSE connections for anonymous visitors, keyed by client IP
	sseVisitors = newLiveStreams(maxSSEPerVisitor, maxSSEVisitors)
)

// sseTiming holds the durations that govern one SSE connection.  They are a struct so tests can shorten them.
type sseTiming struct {

	// maxLifetime is how long one connection may stay open before the server ends it.  The browser
	// reconnects by itself, so this only reclaims connections that were abandoned without a clean close, and
	// spreads reconnects out after a deploy.
	maxLifetime time.Duration

	// maxJitter is added to maxLifetime, by a different amount for each connection, so connections that
	// opened together (after a restart, say) do not all end together.
	maxJitter time.Duration

	// heartbeat is how often a comment line is written when there is nothing else to say.  It keeps proxies
	// from closing an idle connection, and is how the server finds out that a peer has gone away.
	heartbeat time.Duration

	// writeTimeout is how long one write may take.  A peer that stops reading fills its buffers, and
	// without a deadline the write would wait forever.
	writeTimeout time.Duration
}

// sseDefaults is the timing used by the real routes
var sseDefaults = sseTiming{
	maxLifetime:  4 * time.Hour,
	maxJitter:    30 * time.Minute,
	heartbeat:    25 * time.Second,
	writeTimeout: 10 * time.Second,
}

// sseReconnectDelay is sent to the browser as the SSE "retry" field, in milliseconds
const sseReconnectDelay = 5000

// sseKeepAlive is the comment line written on every heartbeat.  Clients ignore comment lines.
const sseKeepAlive = ": keepalive\n\n"

// lifetime returns how long a connection lives, using the client's random ID to pick the jitter.
// Hashing the whole ID matters: an ObjectID's middle bytes are the same for every client in a process,
// and its counter bytes climb one by one, so slicing out part of it would not spread connections out.
func (timing sseTiming) lifetime(client *realtime.Client) time.Duration {

	if timing.maxJitter <= 0 {
		return timing.maxLifetime
	}

	hash := fnv.New32a()
	_, _ = hash.Write(client.ClientID[:]) // hash writes never fail

	return timing.maxLifetime + time.Duration(int64(hash.Sum32())%int64(timing.maxJitter))
}

// sseLimitFor picks the limiter and the owner key for one request.  A signed-in User is counted by their
// User ID, taken from their authorization and never from the URL, so one User cannot spend another's
// places.  Anyone else is counted by client IP, as resolved by the server's trusted-proxy strategy.
func sseLimitFor(authorization model.Authorization, request *http.Request, clientIP func(*http.Request) string) (*liveStreams, string) {

	if authorization.IsAuthenticated() {
		return sseUsers, authorization.UserID.Hex()
	}

	return sseVisitors, clientIP(request)
}

// setEventStreamHeaders sets the headers of an event stream response
func setEventStreamHeaders(w http.ResponseWriter) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Content-Type", model.MimeTypeEventStream)
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Connection", "keep-alive")
}

// serverSentEvent opens a Server-Sent Event stream that relays realtime messages for a single object and topic
func serverSentEvent(ctx *steranko.Context, factory *service.Factory, objectID primitive.ObjectID, topic int) error {

	// RULE: HEAD gets the stream's headers and no stream.  Go discards a HEAD body without
	// ending the request, so opening the stream would hold the connection until it timed out.
	// It takes no place under the caps, and never touches the broker.
	if ctx.Request().Method == http.MethodHead {
		setEventStreamHeaders(ctx.Response().Writer)
		return ctx.NoContent(http.StatusOK)
	}

	limiter, owner := sseLimitFor(getAuthorization(ctx), ctx.Request(), factory.ClientIP)

	return serveEventStream(ctx.Response().Writer, ctx.Request(), factory.RealtimeBroker(), limiter, owner, objectID, topic, sseDefaults)
}

// serveEventStream relays one object's realtime messages to one browser until the browser leaves, the
// connection's lifetime ends, a write fails, or the broker shuts down.  It holds one place under the
// limiter for exactly that long: the single deferred release below covers every way out, panics included.
//
// Messages are droppable "something changed" nudges, so a reconnect needs no event IDs or replay.  The
// browser's EventSource reconnects by itself, and the page it reloads, or the next nudge, brings it current.
func serveEventStream(w http.ResponseWriter, request *http.Request, broker *realtime.Broker, limiter *liveStreams, owner string, objectID primitive.ObjectID, topic int, timing sseTiming) error {

	const location = "handler.serveEventStream"

	// Make sure that the writer supports flushing.
	if _, ok := w.(http.Flusher); !ok {
		return derp.Internal(location, "Streaming Not Supported")
	}

	// Turn the connection away before any stream headers go out, so the refusal is a plain 429
	release, ok := limiter.acquire(sseOwnerName, owner)

	if !ok {
		refuseTooManyStreams(w, sseRetryAfter, "too many open event streams")
		return nil
	}

	defer release()

	client := realtime.NewClient(request, objectID, topic)

	// The connection ends when the browser leaves or its lifetime runs out
	lifetime, cancel := context.WithTimeout(request.Context(), timing.lifetime(client))
	defer cancel()

	// Attach to the broker, and detach on the way out.  Subscribe gives up if the broker is closed.
	if !broker.Subscribe(lifetime, client) {
		return nil
	}

	defer broker.Unsubscribe(client)

	setEventStreamHeaders(w)

	controller := http.NewResponseController(w)

	// write sends one chunk and flushes it, under a fresh write deadline each time.  A peer that has
	// stopped reading hits the deadline and the connection is dropped, instead of waiting on it forever.
	write := func(text string) error {

		if err := controller.SetWriteDeadline(time.Now().Add(timing.writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}

		if _, err := io.WriteString(w, text); err != nil {
			return err
		}

		return controller.Flush()
	}

	// Start the stream, and tell the browser how long to wait before reconnecting
	if err := write(fmt.Sprintf("retry: %d\n\n", sseReconnectDelay)); err != nil {
		return nil // the peer is already gone
	}

	heartbeat := time.NewTicker(timing.heartbeat)
	defer heartbeat.Stop()

	// Don't close the connection, instead loop until it ends.  Write failures mean the peer is gone, which
	// is routine, so they end the connection quietly instead of being reported as errors.
	for {

		select {

		case <-lifetime.Done():
			return nil

		case <-broker.Done():
			return nil

		case <-heartbeat.C:
			if err := write(sseKeepAlive); err != nil {
				return nil
			}

		case message := <-client.WriteChannel:

			text := fmt.Sprintf("data: %s\n\n", message.Data)

			if message.Event != "" {
				text = fmt.Sprintf("event: %s\n", message.Event) + text
			}

			if err := write(text); err != nil {
				return nil
			}
		}
	}
}
