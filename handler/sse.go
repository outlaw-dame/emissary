package handler

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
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
// broker client, so each is capped per owner, across a Domain, and across the whole process.  The counts
// are in memory, like the broker, so they are per process.  Everything except maxSSEProcess is counted
// separately for each Domain (see sseLimits).
const (

	// maxSSEPerUser is how many SSE connections one signed-in User may hold open at once on one Domain,
	// across every /@me/sse route and import-progress.  A page opens a handful of them (the navigation,
	// inbox and notification widgets each connect on their own), and a person may have a few tabs open, so
	// 64 is several tabs of several connections each, with room to spare.
	maxSSEPerUser = 64

	// maxSSEUsers is the most SSE connections signed-in Users may hold together on one Domain.  Together
	// with maxSSEVisitors it bounds one Domain at 12,000 connections.
	maxSSEUsers = 10000

	// maxSSEPerVisitor is how many SSE connections one anonymous client may hold open at once on one
	// Domain's public Streams.  A client is one IPv4 address, or one IPv6 /64 block (see visitorKey), as
	// resolved by the server's client IP strategy.  Everyone behind one address shares the allowance: an
	// office, a mobile carrier, a SLAAC network without NAT66, or (when the strategy is not set up for the
	// proxy in front of the server) every visitor at once.  It is more than one page needs, but far below
	// what one script could open.
	maxSSEPerVisitor = 20

	// maxSSEVisitors is the most SSE connections anonymous visitors may hold together on one Domain.  It
	// is lower than maxSSEUsers so that a crowd of anonymous visitors, or one spread over many addresses,
	// cannot use up the room that signed-in Users need.
	maxSSEVisitors = 2000

	// maxSSEProcess is the most SSE connections the whole process holds, across every Domain, users and
	// visitors together.  Each Domain's own ceilings add up to 12,000, so with several Domains they could
	// pass the process's file descriptor limit; this one cannot.  It is sized for the common limit of
	// 65,536 descriptors, leaving room for database connections, files and outgoing requests.  A host with
	// a lower limit should raise it (ulimit -n) rather than rely on this number.
	maxSSEProcess = 20000

	// sseRetryAfter is the number of seconds a refused connection is told to wait.  The htmx SSE extension
	// also backs off by itself, so this only needs to be long enough not to invite a tight loop.
	sseRetryAfter = 15

	// sseOwnerName is the shared name every SSE route counts under, so the cap covers all of a User's routes
	sseOwnerName = "sse"
)

// sseProcess counts open SSE connections across every Domain in the process
var sseProcess = &sharedCeiling{limit: maxSSEProcess}

// sseLimits are the two limiters of one Domain.  Every Domain on a server has its own broker, so each has
// its own counts too, and a busy Domain cannot use up the places of the others.  The per-owner caps and
// per-Domain ceilings above are therefore per Domain; both limiters also count against sseProcess.
type sseLimits struct {

	// users counts open SSE connections for signed-in Users, keyed by User ID
	users *liveStreams

	// visitors counts open SSE connections for anonymous visitors, keyed by client network (see visitorKey)
	visitors *liveStreams
}

// sseDomains holds the limits of each Domain, by hostname.  The hostname comes from the server's own
// configuration and never from a request, so this cannot grow past the number of Domains.
var sseDomains sync.Map

// newSSELimits makes the limits for one Domain
func newSSELimits() *sseLimits {
	return newSSELimitsUnder(sseProcess)
}

// newSSELimitsUnder makes the limits for one Domain, counting against this process-wide ceiling
func newSSELimitsUnder(process *sharedCeiling) *sseLimits {

	users := newLiveStreams(maxSSEPerUser, maxSSEUsers)
	users.shared = process

	visitors := newLiveStreams(maxSSEPerVisitor, maxSSEVisitors)
	visitors.shared = process

	return &sseLimits{users: users, visitors: visitors}
}

// sseLimitsFor returns the limits for the Domain with this hostname, creating them on first use
func sseLimitsFor(hostname string) *sseLimits {

	if existing, ok := sseDomains.Load(hostname); ok {
		return existing.(*sseLimits)
	}

	result, _ := sseDomains.LoadOrStore(hostname, newSSELimits())
	return result.(*sseLimits)
}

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

// visitorKey turns a client IP into the key an anonymous visitor is counted under.  An IPv4 address is
// counted as it is.  An IPv6 address is counted by its /64, because that is the smallest block a network
// hands to one subscriber, and a client holding one can use any address in it: counting each address on
// its own would give that client a fresh allowance for every address it tried.  An IPv4-mapped IPv6 address
// (::ffff:203.0.113.9) is the same client as its IPv4 form, so it is converted first.  It returns false for
// anything that is not an IP address, including the empty string.
func visitorKey(clientIP string) (string, bool) {

	address, err := netip.ParseAddr(clientIP)

	if err != nil {
		return "", false
	}

	address = address.Unmap()

	if address.Is4() {
		return address.String(), true
	}

	return netip.PrefixFrom(address, 64).Masked().String(), true
}

// sseLimitFor picks the limiter and the owner key for one request.  A signed-in User is counted by their
// User ID, taken from their authorization and never from the URL, so one User cannot spend another's
// places.  Anyone else is counted by client network, as resolved by the server's trusted-proxy strategy.
// It returns false when there is no usable client IP: the caller must refuse, because every such
// visitor would otherwise share one bucket.
func sseLimitFor(limits *sseLimits, authorization model.Authorization, request *http.Request, clientIP func(*http.Request) string) (*liveStreams, string, bool) {

	if authorization.IsAuthenticated() {
		return limits.users, authorization.UserID.Hex(), true
	}

	key, ok := visitorKey(clientIP(request))
	return limits.visitors, key, ok
}

// sseLogInterval is the least time between two log lines of one kind about visitors, so a flood of
// them cannot flood the log
const sseLogInterval = time.Minute

// sseLogGate lets one log line through per interval
type sseLogGate struct {
	last atomic.Int64 // unix nanoseconds of the last line let through
}

// allow returns true for the first call in each interval, and false for the rest
func (gate *sseLogGate) allow(now time.Time) bool {
	stamp := now.UnixNano()
	last := gate.last.Load()
	return stamp-last >= int64(sseLogInterval) && gate.last.CompareAndSwap(last, stamp)
}

var (
	// sseUnidentifiedLog limits the log about visitors that could not be identified
	sseUnidentifiedLog sseLogGate

	// sseProxyHeadersLog limits the log about proxy headers that the client IP strategy ignores
	sseProxyHeadersLog sseLogGate
)

// refuseUnidentified answers a visitor whose client IP could not be resolved.  Counting them under one
// shared key would let any few of them lock out all the rest, so they are turned away, and the log says
// why: the usual cause is a client IP strategy that does not match the proxy in front of the server.
func refuseUnidentified(writer http.ResponseWriter, request *http.Request) {

	if sseUnidentifiedLog.allow(time.Now()) {
		derp.Report(derp.Internal("handler.serveEventStream", "Refusing an anonymous event stream: the client IP could not be resolved.  Check that the server's clientIpStrategy matches its proxy (for example SINGLE-IP-HEADER, or RIGHTMOST-TRUSTED-COUNT)", request.URL.Path))
	}

	writer.Header().Set("Cache-Control", "no-store")
	http.Error(writer, "cannot identify client", http.StatusForbidden)
}

// sseClientIP wraps the server's client IP resolver for the anonymous SSE routes.  It never changes the
// answer.  When the strategy is the direct REMOTE-ADDR one but the request carries proxy headers, the
// server is probably behind a proxy it was not told about: every visitor then resolves to the proxy's
// address and shares one allowance of maxSSEPerVisitor.  The headers are not used for keying, because a
// client could set them itself.  The warning is logged at most once a minute.
func sseClientIP(resolve func(*http.Request) string, isDirect func() bool) func(*http.Request) string {

	return func(request *http.Request) string {

		if isDirect() && hasProxyHeaders(request) && sseProxyHeadersLog.allow(time.Now()) {
			derp.Report(derp.Internal("handler.serveSSE", "Anonymous event streams are keyed by the connecting address, but this request has proxy headers (X-Forwarded-For or Forwarded).  If the server is behind a proxy, every visitor shares one allowance: set clientIpStrategy to read the proxy's header", request.URL.Path))
		}

		return resolve(request)
	}
}

// hasProxyHeaders returns true when the request names a forwarding proxy
func hasProxyHeaders(request *http.Request) bool {
	return request.Header.Get("X-Forwarded-For") != "" || request.Header.Get("Forwarded") != ""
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

	return serveDomainSSE(ctx.Response().Writer, ctx.Request(), factory, getAuthorization(ctx), objectID, topic, sseDefaults)
}

// sseDomain is the part of a Domain's Factory that serving an event stream needs
type sseDomain interface {
	Hostname() string
	ClientIP(request *http.Request) string
	ClientIPIsDirect() bool
	RealtimeBroker() *realtime.Broker
}

// serveDomainSSE serves one event stream for one Domain, under that Domain's limits.  The limits are keyed
// by the hostname in the Domain's own configuration, never by anything the request says.
func serveDomainSSE(w http.ResponseWriter, request *http.Request, domain sseDomain, authorization model.Authorization, objectID primitive.ObjectID, topic int, timing sseTiming) error {
	return serveSSE(w, request, sseLimitsFor(domain.Hostname()), authorization, sseClientIP(domain.ClientIP, domain.ClientIPIsDirect), domain.RealtimeBroker(), objectID, topic, timing)
}

// serveSSE counts one connection under its owner's limits, and serves it.  A visitor whose client IP cannot
// be resolved is refused before anything else happens.
func serveSSE(w http.ResponseWriter, request *http.Request, limits *sseLimits, authorization model.Authorization, clientIP func(*http.Request) string, broker *realtime.Broker, objectID primitive.ObjectID, topic int, timing sseTiming) error {

	limiter, owner, ok := sseLimitFor(limits, authorization, request, clientIP)

	if !ok {
		refuseUnidentified(w, request)
		return nil
	}

	return serveEventStream(w, request, broker, limiter, owner, objectID, topic, timing)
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
	// The deadline is cleared again when the write is done: the heartbeat is longer than the write timeout,
	// so a deadline left in place would have passed by the time the stream ends, and net/http's closing
	// chunk would fail, leaving the client with an "unexpected EOF" instead of a clean end.
	write := func(text string) error {

		if err := controller.SetWriteDeadline(time.Now().Add(timing.writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return err
		}

		defer func() { _ = controller.SetWriteDeadline(time.Time{}) }()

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
