package handler

import (
	"bufio"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	derpconsole "github.com/EmissarySocial/emissary/tools/derp-console"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// fastSSE is timing short enough for tests, and long enough not to fire by accident
var fastSSE = sseTiming{
	maxLifetime:  time.Minute,
	heartbeat:    time.Minute,
	writeTimeout: time.Second,
}

// sseTestServer serves serveEventStream, taking the owner from the X-Owner header
type sseTestServer struct {
	*httptest.Server
	broker  *realtime.Broker
	limiter *liveStreams
	object  primitive.ObjectID
}

func newSSETestServer(t *testing.T, limiter *liveStreams, timing sseTiming) *sseTestServer {
	t.Helper()

	result := &sseTestServer{
		broker:  realtime.NewBroker(make(chan realtime.Message)),
		limiter: limiter,
		object:  primitive.NewObjectID(),
	}

	result.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = serveEventStream(w, r, result.broker, limiter, r.Header.Get("X-Owner"), result.object, realtime.TopicAll, timing)
	}))

	t.Cleanup(result.Close)
	t.Cleanup(result.broker.Close)
	return result
}

// connect opens a stream for an owner and returns the response.  Cancelling the returned function hangs up.
func (server *sseTestServer) connect(t *testing.T, owner string) (*http.Response, context.CancelFunc) {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL, nil)
	require.NoError(t, err)
	request.Header.Set("X-Owner", owner)

	response, err := server.Client().Do(request)
	require.NoError(t, err)
	t.Cleanup(func() { _ = response.Body.Close() })

	return response, cancel
}

// open connects and waits for the stream's first line, so the connection is known to be attached
func (server *sseTestServer) open(t *testing.T, owner string) (*bufio.Reader, context.CancelFunc) {
	t.Helper()

	response, cancel := server.connect(t, owner)
	require.Equal(t, http.StatusOK, response.StatusCode)

	reader := bufio.NewReader(response.Body)
	line, err := reader.ReadString('\n')
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(line, "retry:"), line)

	return reader, cancel
}

// eventually polls until the condition holds
func eventually(t *testing.T, what string, condition func() bool) {
	t.Helper()
	require.Eventually(t, condition, 5*time.Second, 5*time.Millisecond, what)
}

func (limiter *liveStreams) held() int {
	limiter.mutex.Lock()
	defer limiter.mutex.Unlock()
	return limiter.total
}

func TestServeEventStream_RefusesPastTheOwnerCap(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(2, 0), fastSSE)

	server.open(t, "alice")
	server.open(t, "alice")

	response, _ := server.connect(t, "alice")
	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Equal(t, "15", response.Header.Get("Retry-After"))
	require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
	require.NotEqual(t, model.MimeTypeEventStream, response.Header.Get("Content-Type"), "a refusal must not claim to be a stream")

	server.open(t, "bob") // another owner has their own count
}

func TestServeEventStream_RefusesPastTheGlobalCeiling(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(5, 2), fastSSE)

	server.open(t, "a")
	server.open(t, "b")

	response, _ := server.connect(t, "c")
	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)
	require.Equal(t, "15", response.Header.Get("Retry-After"))
}

func TestServeEventStream_FreesThePlaceWhenTheBrowserLeaves(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(1, 0), fastSSE)

	_, hangUp := server.open(t, "alice")

	response, _ := server.connect(t, "alice")
	require.Equal(t, http.StatusTooManyRequests, response.StatusCode)

	hangUp()
	eventually(t, "place is released after hang up", func() bool { return server.limiter.held() == 0 })

	server.open(t, "alice")
}

func TestServeEventStream_DeliversMessages(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(2, 0), fastSSE)
	reader, _ := server.open(t, "alice")

	// Publish until the broker has the client attached and a message comes through
	stop := make(chan struct{})
	defer close(stop)

	go func() {
		for {
			select {
			case <-stop:
				return
			case <-time.After(5 * time.Millisecond):
				server.broker.Send(realtime.NewMessage_Updated(server.object))
			}
		}
	}()

	var lines []string
	for len(lines) < 3 {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)
		lines = append(lines, strings.TrimRight(line, "\n"))
	}

	require.Equal(t, "", lines[0]) // blank line that ends the retry field
	require.Equal(t, "event: "+server.object.Hex(), lines[1])
	require.True(t, strings.HasPrefix(lines[2], "data: "), lines[2])
}

func TestServeEventStream_EndsAtTheLifetime(t *testing.T) {

	timing := fastSSE
	timing.maxLifetime = 100 * time.Millisecond

	server := newSSETestServer(t, newLiveStreams(1, 0), timing)

	response, _ := server.connect(t, "alice")

	finished := make(chan struct{})
	go func() {
		defer close(finished)
		_, _ = bufio.NewReader(response.Body).WriteTo(discard{})
	}()

	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream outlived its maximum lifetime")
	}

	eventually(t, "place is released at the lifetime", func() bool { return server.limiter.held() == 0 })
}

type discard struct{}

func (discard) Write(p []byte) (int, error) { return len(p), nil }

func TestSSETiming_LifetimeSpreadsConnections(t *testing.T) {

	timing := sseTiming{maxLifetime: time.Hour, maxJitter: 30 * time.Minute}
	seen := make(map[time.Duration]bool)

	for range 200 {
		lifetime := timing.lifetime(realtime.NewClient(nil, primitive.NewObjectID(), realtime.TopicAll))
		require.GreaterOrEqual(t, lifetime, time.Hour)
		require.Less(t, lifetime, time.Hour+30*time.Minute)
		seen[lifetime] = true
	}

	require.Greater(t, len(seen), 150, "lifetimes should differ from one connection to the next")

	timing.maxJitter = 0
	require.Equal(t, time.Hour, timing.lifetime(realtime.NewClient(nil, primitive.NewObjectID(), realtime.TopicAll)))
}

func TestServeEventStream_WritesHeartbeats(t *testing.T) {

	timing := fastSSE
	timing.heartbeat = 20 * time.Millisecond

	server := newSSETestServer(t, newLiveStreams(1, 0), timing)
	reader, hangUp := server.open(t, "alice")

	// If no heartbeat ever comes, hanging up turns the blocked read below into an error
	timer := time.AfterFunc(5*time.Second, hangUp)
	defer timer.Stop()

	for {
		line, err := reader.ReadString('\n')
		require.NoError(t, err)

		if strings.HasPrefix(line, ": keepalive") {
			return
		}
	}
}

// stuckWriter is a response whose peer has stopped reading: after `allowed` writes, each write blocks
// until the write deadline passes, or forever if no deadline was set.
type stuckWriter struct {
	header    http.Header
	allowed   int32
	writes    atomic.Int32
	deadlines atomic.Int32
	deadline  atomic.Int64 // unix nanos
	release   chan struct{}
	panics    bool
}

func newStuckWriter(allowed int32) *stuckWriter {
	return &stuckWriter{header: http.Header{}, allowed: allowed, release: make(chan struct{})}
}

func (w *stuckWriter) Header() http.Header { return w.header }
func (w *stuckWriter) WriteHeader(int)     {}
func (w *stuckWriter) Flush()              {}
func (w *stuckWriter) SetWriteDeadline(t time.Time) error {
	w.deadlines.Add(1)

	if t.IsZero() {
		w.deadline.Store(0) // cleared
		return nil
	}

	w.deadline.Store(t.UnixNano())
	return nil
}

func (w *stuckWriter) Write(p []byte) (int, error) {

	if w.writes.Add(1) <= w.allowed {
		return len(p), nil
	}

	if w.panics {
		panic("connection torn down mid-write")
	}

	deadline := w.deadline.Load()

	if deadline == 0 {
		<-w.release // no deadline was ever set: this is the hang the deadline prevents
		return 0, os.ErrClosed
	}

	select {
	case <-time.After(time.Until(time.Unix(0, deadline))):
		return 0, os.ErrDeadlineExceeded
	case <-w.release:
		return 0, os.ErrClosed
	}
}

func TestServeEventStream_DropsAPeerThatStopsReading(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	defer broker.Close()

	limiter := newLiveStreams(1, 0)
	object := primitive.NewObjectID()
	writer := newStuckWriter(1) // the "retry" line goes through, then the peer stalls

	timing := fastSSE
	timing.heartbeat = 10 * time.Millisecond
	timing.writeTimeout = 50 * time.Millisecond

	t.Cleanup(func() { close(writer.release) })

	request := httptest.NewRequest(http.MethodGet, "/sse", nil)
	done := make(chan error, 1)

	go func() {
		done <- serveEventStream(writer, request, broker, limiter, "alice", object, realtime.TopicAll, timing)
	}()

	// While that writer is stuck, publishing must not block
	published := make(chan struct{})
	go func() {
		defer close(published)
		for range 500 {
			broker.Send(realtime.NewMessage_Updated(object))
		}
	}()

	select {
	case <-published:
	case <-time.After(5 * time.Second):
		t.Fatal("the broker blocked on a stuck peer")
	}

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("a peer that stopped reading was never dropped")
	}

	require.GreaterOrEqual(t, writer.deadlines.Load(), int32(2), "every write sets its own deadline")
	require.Zero(t, limiter.held(), "the dropped connection gave its place back")
}

func TestServeEventStream_ReleasesThePlaceWhenAWritePanics(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	defer broker.Close()

	limiter := newLiveStreams(1, 0)
	writer := newStuckWriter(1)
	writer.panics = true

	timing := fastSSE
	timing.heartbeat = 5 * time.Millisecond

	request := httptest.NewRequest(http.MethodGet, "/sse", nil)

	require.Panics(t, func() {
		_ = serveEventStream(writer, request, broker, limiter, "alice", primitive.NewObjectID(), realtime.TopicAll, timing)
	})

	require.Zero(t, limiter.held())

	_, ok := limiter.acquire(sseOwnerName, "alice")
	require.True(t, ok)
}

func TestServeEventStream_EndsWhenTheBrokerCloses(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(1, 0), fastSSE)

	response, _ := server.connect(t, "alice")
	finished := make(chan struct{})

	go func() {
		defer close(finished)
		_, _ = bufio.NewReader(response.Body).WriteTo(discard{})
	}()

	eventually(t, "connection attached", func() bool { return server.limiter.held() == 1 })
	server.broker.Close()

	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("the stream kept running after the broker closed")
	}

	eventually(t, "place is released when the broker closes", func() bool { return server.limiter.held() == 0 })
}

func TestServeEventStream_ClosedBrokerNeitherBlocksNorLeaks(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(1, 0), fastSSE)
	server.broker.Close()

	// A request that hangs fails the test here, instead of stalling the whole run
	server.Client().Timeout = 5 * time.Second

	// Warm the client's connection pool first, so only the handler goroutines are counted
	response, _ := server.connect(t, "alice")
	_, _ = bufio.NewReader(response.Body).WriteTo(discard{})
	baseline := runtime.NumGoroutine()

	for range 50 {
		response, _ := server.connect(t, "alice")
		_, _ = bufio.NewReader(response.Body).WriteTo(discard{})
	}

	require.Zero(t, server.limiter.held(), "every refused attach gave its place back")
	eventually(t, "no goroutines pile up behind a closed broker", func() bool {
		return runtime.NumGoroutine() <= baseline+5
	})
}

func TestServeEventStream_ConnectCyclesDoNotLeakGoroutines(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(100, 0), fastSSE)

	// One full cycle first, so the HTTP client and server have their steady goroutines
	_, hangUp := server.open(t, "alice")
	hangUp()
	eventually(t, "warm-up released", func() bool { return server.limiter.held() == 0 })
	baseline := runtime.NumGoroutine()

	for range 50 {
		_, hangUp := server.open(t, "alice")
		hangUp()
	}

	eventually(t, "every place released", func() bool { return server.limiter.held() == 0 })
	eventually(t, "goroutines settle after the cycles", func() bool {
		return runtime.NumGoroutine() <= baseline+5
	})
}

func TestSSELimitFor(t *testing.T) {

	limits := newSSELimits()
	request := httptest.NewRequest(http.MethodGet, "/@me/sse", nil)
	request.Header.Set("X-Forwarded-For", "6.6.6.6") // must never be consulted directly
	clientIP := func(*http.Request) string { return "203.0.113.9" }

	userID := primitive.NewObjectID()
	signedIn := model.NewAuthorization()
	signedIn.UserID = userID

	limiter, owner, ok := sseLimitFor(limits, signedIn, request, clientIP)
	require.True(t, ok)
	require.Same(t, limits.users, limiter)
	require.Equal(t, userID.Hex(), owner, "a signed-in user is counted by user ID, not by address")

	otherUser := model.NewAuthorization()
	otherUser.UserID = primitive.NewObjectID()
	_, otherOwner, _ := sseLimitFor(limits, otherUser, request, clientIP)
	require.NotEqual(t, owner, otherOwner, "users do not share a bucket")

	limiter, owner, ok = sseLimitFor(limits, model.NewAuthorization(), request, clientIP)
	require.True(t, ok)
	require.Same(t, limits.visitors, limiter)
	require.Equal(t, "203.0.113.9", owner, "visitors are counted by the resolved client IP")

	// Taking a place as a signed-in user leaves the anonymous count alone
	before := limits.visitors.held()
	userLimiter, userOwner, _ := sseLimitFor(limits, signedIn, request, clientIP)
	release, ok := userLimiter.acquire(sseOwnerName, userOwner)
	require.True(t, ok)
	require.Equal(t, before, limits.visitors.held())
	release()
}

func TestVisitorKey(t *testing.T) {

	key := func(ip string) string {
		result, ok := visitorKey(ip)
		require.True(t, ok, ip)
		return result
	}

	// IPv4 is counted address by address
	require.Equal(t, "203.0.113.9", key("203.0.113.9"))
	require.NotEqual(t, key("203.0.113.9"), key("203.0.113.10"))

	// An IPv4-mapped IPv6 address is the same client as its IPv4 form
	require.Equal(t, key("203.0.113.9"), key("::ffff:203.0.113.9"))

	// Every address in one /64 is one client
	require.Equal(t, key("2001:db8:1:2::1"), key("2001:db8:1:2:ffff:ffff:ffff:ffff"))
	require.Equal(t, key("2001:db8:1:2::1"), key("2001:DB8:1:2:0:0:0:1"), "spelling does not matter")
	require.Equal(t, key("2001:db8:1:2::1"), key("2001:db8:1:2::1%eth0"), "a zone is not a different client")

	// A different /64 is a different client
	require.NotEqual(t, key("2001:db8:1:2::1"), key("2001:db8:1:3::1"))
	require.NotEqual(t, key("2001:db8:1:2::1"), key("2001:db8:2:2::1"))

	// Nothing that is not an address gets a bucket
	for _, bad := range []string{"", " ", "not-an-ip", "203.0.113.9:443", "203.0.113.999", "203.0.113.9, 6.6.6.6"} {
		_, ok := visitorKey(bad)
		require.False(t, ok, bad)
	}
}

func TestSSELimitFor_UnidentifiedVisitorsAreRefused(t *testing.T) {

	limits := newSSELimits()
	request := httptest.NewRequest(http.MethodGet, "/sse", nil)

	_, _, ok := sseLimitFor(limits, model.NewAuthorization(), request, func(*http.Request) string { return "" })
	require.False(t, ok)

	// A signed-in user needs no client IP
	signedIn := model.NewAuthorization()
	signedIn.UserID = primitive.NewObjectID()
	_, _, ok = sseLimitFor(limits, signedIn, request, func(*http.Request) string { return "" })
	require.True(t, ok)
}

func TestServeSSE_RefusesAnUnidentifiedVisitorAndServesTheRest(t *testing.T) {

	sseUnidentifiedLog.last.Store(time.Now().UnixNano()) // keep the report out of the test output

	broker := realtime.NewBroker(make(chan realtime.Message))
	defer broker.Close()

	limits := newSSELimits()
	object := primitive.NewObjectID()
	request := httptest.NewRequest(http.MethodGet, "/sse", nil)

	// No client IP: refused, with no stream and no place taken
	recorder := httptest.NewRecorder()
	err := serveSSE(recorder, request, limits, model.NewAuthorization(), func(*http.Request) string { return "" }, broker, object, realtime.TopicAll, fastSSE)
	require.NoError(t, err)
	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.NotEqual(t, model.MimeTypeEventStream, recorder.Header().Get("Content-Type"))
	require.Zero(t, limits.visitors.held())

	// A resolvable client IP is served, and counted as a visitor
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	recorder = httptest.NewRecorder()

	go func() {
		served <- serveSSE(recorder, request.WithContext(ctx), limits, model.NewAuthorization(), func(*http.Request) string { return "203.0.113.9" }, broker, object, realtime.TopicAll, fastSSE)
	}()

	eventually(t, "visitor counted", func() bool { return limits.visitors.held() == 1 })
	require.Zero(t, limits.users.held())
	cancel()
	require.NoError(t, <-served)
	require.Zero(t, limits.visitors.held())
}

func TestRefuseUnidentified(t *testing.T) {

	sseUnidentifiedLog.last.Store(time.Now().UnixNano()) // keep the report out of the test output

	recorder := httptest.NewRecorder()
	refuseUnidentified(recorder, httptest.NewRequest(http.MethodGet, "/sse", nil))

	require.Equal(t, http.StatusForbidden, recorder.Code)
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
}

func TestVisitorCap_AppliesAcrossAnIPv6Block(t *testing.T) {

	limits := &sseLimits{users: newLiveStreams(1, 0), visitors: newLiveStreams(2, 0)}
	request := httptest.NewRequest(http.MethodGet, "/sse", nil)
	var releases []func()

	// Rotate through addresses of one /64: after two connections, the rest are refused
	for index, ip := range []string{"2001:db8:1:2::1", "2001:db8:1:2::2", "2001:db8:1:2:aaaa::3"} {
		ip := ip
		limiter, owner, ok := sseLimitFor(limits, model.NewAuthorization(), request, func(*http.Request) string { return ip })
		require.True(t, ok)

		release, granted := limiter.acquire(sseOwnerName, owner)
		require.Equal(t, index < 2, granted, ip)

		if granted {
			releases = append(releases, release)
		}
	}

	// Another /64 has its own allowance
	limiter, owner, _ := sseLimitFor(limits, model.NewAuthorization(), request, func(*http.Request) string { return "2001:db8:1:3::1" })
	release, granted := limiter.acquire(sseOwnerName, owner)
	require.True(t, granted)
	releases = append(releases, release)

	for _, release := range releases {
		release()
	}

	require.Zero(t, limits.visitors.held())
}

func TestSSELimitsFor_AreSeparatePerDomain(t *testing.T) {

	one, two := sseLimitsFor("one.sse.test"), sseLimitsFor("two.sse.test")

	require.Same(t, one, sseLimitsFor("one.sse.test"), "a Domain keeps its limits")
	require.NotSame(t, one, two)
	require.NotSame(t, one.users, two.users)
	require.NotSame(t, one.visitors, two.visitors)

	// One Domain filling its places leaves the other's untouched
	var releases []func()

	for range maxSSEPerVisitor {
		release, ok := one.visitors.acquire(sseOwnerName, "203.0.113.9")
		require.True(t, ok)
		releases = append(releases, release)
	}

	_, ok := one.visitors.acquire(sseOwnerName, "203.0.113.9")
	require.False(t, ok)

	release, ok := two.visitors.acquire(sseOwnerName, "203.0.113.9")
	require.True(t, ok, "the same address on another Domain has its own allowance")
	release()

	for _, release := range releases {
		release()
	}
}

func TestServeEventStream_EndsCleanlyAfterTheWriteTimeout(t *testing.T) {

	// The write timeout (50ms) is far shorter than the lifetime (300ms), as the real heartbeat is
	// longer than the real write timeout.  A deadline left armed would have passed when the stream
	// ends, and net/http's closing chunk would fail with "unexpected EOF" at the client.
	timing := fastSSE
	timing.maxLifetime = 300 * time.Millisecond
	timing.writeTimeout = 50 * time.Millisecond

	server := newSSETestServer(t, newLiveStreams(1, 0), timing)
	response, _ := server.connect(t, "alice")

	body, err := io.ReadAll(response.Body)
	require.NoError(t, err, "the stream ended with a clean closing chunk")
	require.True(t, strings.HasPrefix(string(body), "retry:"), string(body))
}

func TestServeEventStream_ClearsTheWriteDeadlineAfterEachWrite(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	defer broker.Close()

	writer := newStuckWriter(100)
	timing := fastSSE
	timing.maxLifetime = 50 * time.Millisecond

	require.NoError(t, serveEventStream(writer, httptest.NewRequest(http.MethodGet, "/sse", nil), broker, newLiveStreams(1, 0), "alice", primitive.NewObjectID(), realtime.TopicAll, timing))

	require.Zero(t, writer.deadline.Load(), "no deadline is left set when the stream ends")
	require.GreaterOrEqual(t, writer.deadlines.Load(), int32(2), "set, then cleared")
}

// plainWriter is a response that cannot flush
type plainWriter struct{ header http.Header }

func (w plainWriter) Header() http.Header         { return w.header }
func (w plainWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w plainWriter) WriteHeader(int)             {}

func TestServeEventStream_RefusesAWriterThatCannotFlush(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	defer broker.Close()

	limiter := newLiveStreams(1, 0)
	writer := plainWriter{header: http.Header{}}

	err := serveEventStream(writer, httptest.NewRequest(http.MethodGet, "/sse", nil), broker, limiter, "alice", primitive.NewObjectID(), realtime.TopicAll, fastSSE)

	require.Error(t, err)
	require.Empty(t, writer.header.Get("Content-Type"), "no stream was started")
	require.Zero(t, limiter.held())
}

func TestServeEventStream_ClosedBrokerStartsNoStream(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	broker.Close()

	limiter := newLiveStreams(1, 0)
	recorder := httptest.NewRecorder()

	err := serveEventStream(recorder, httptest.NewRequest(http.MethodGet, "/sse", nil), broker, limiter, "alice", primitive.NewObjectID(), realtime.TopicAll, fastSSE)

	require.NoError(t, err)
	require.Empty(t, recorder.Header().Get("Content-Type"), "no stream headers on a refused attach")
	require.Empty(t, recorder.Body.String(), "nothing is written when the broker is closed")
	require.Zero(t, limiter.held())
}

func TestServeEventStream_SetsStreamHeaders(t *testing.T) {

	server := newSSETestServer(t, newLiveStreams(1, 0), fastSSE)
	response, _ := server.connect(t, "alice")

	require.Equal(t, http.StatusOK, response.StatusCode)
	require.Equal(t, model.MimeTypeEventStream, response.Header.Get("Content-Type"))
	require.Equal(t, "no-store", response.Header.Get("Cache-Control"))
	require.Equal(t, "*", response.Header.Get("Access-Control-Allow-Origin"))
}

func TestBrokerWaker_ClosedBrokerLeavesNothingRunning(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	broker.Close()

	waker := brokerWaker{broker: broker, request: httptest.NewRequest(http.MethodGet, "/stream", nil), objectID: primitive.NewObjectID(), topic: realtime.TopicNotificationLog}

	// Warm up, then count: a failed attach must not leave a goroutine behind, even if the
	// caller's context never ends and the cleanup is never called
	_, stop := waker.Subscribe(context.Background())
	stop()
	baseline := runtime.NumGoroutine()

	for range 20 {
		wake, _ := waker.Subscribe(context.Background())
		require.NotNil(t, wake)
	}

	eventually(t, "a failed attach starts no relay goroutine", func() bool {
		return runtime.NumGoroutine() <= baseline+3
	})
}

func TestSSELimits_VisitorsAreTighterThanUsers(t *testing.T) {
	require.Less(t, maxSSEVisitors, maxSSEUsers, "anonymous visitors must not be able to crowd out signed-in users")
	require.Less(t, maxSSEPerVisitor, maxSSEPerUser)
}

// reportRecorder is a derp.Reporter that keeps every error reported to it
type reportRecorder struct {
	lock   sync.Mutex
	errors []error
}

func (recorder *reportRecorder) Report(err error) {
	recorder.lock.Lock()
	defer recorder.lock.Unlock()
	recorder.errors = append(recorder.errors, err)
}

func (recorder *reportRecorder) count() int {
	recorder.lock.Lock()
	defer recorder.lock.Unlock()
	return len(recorder.errors)
}

// recordReports routes every derp.Report to a recorder until the test ends
func recordReports(t *testing.T) *reportRecorder {
	t.Helper()

	recorder := &reportRecorder{}
	derp.SetPlugins(recorder)
	t.Cleanup(func() { derp.SetPlugins(derpconsole.New()) })
	return recorder
}

func TestSSELogGate_LetsOneLineThroughPerInterval(t *testing.T) {

	var gate sseLogGate
	start := time.Now()

	require.True(t, gate.allow(start))
	require.False(t, gate.allow(start.Add(time.Second)))
	require.False(t, gate.allow(start.Add(sseLogInterval-time.Second)))
	require.True(t, gate.allow(start.Add(sseLogInterval)))
	require.False(t, gate.allow(start.Add(sseLogInterval+time.Second)))
}

func TestRefuseUnidentified_LogsOncePerInterval(t *testing.T) {

	recorder := recordReports(t)
	sseUnidentifiedLog.last.Store(0)
	t.Cleanup(func() { sseUnidentifiedLog.last.Store(time.Now().UnixNano()) })

	for range 5 {
		recorder := httptest.NewRecorder()
		refuseUnidentified(recorder, httptest.NewRequest(http.MethodGet, "/sse", nil))
		require.Equal(t, http.StatusForbidden, recorder.Code, "every visitor is refused, however often the log is written")
	}

	require.Equal(t, 1, recorder.count(), "a flood of unidentified visitors writes one log line")

	// Once the interval has passed, the next one is logged again
	sseUnidentifiedLog.last.Store(time.Now().Add(-2 * sseLogInterval).UnixNano())
	refuseUnidentified(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/sse", nil))
	require.Equal(t, 2, recorder.count())
}

func TestSSEClientIP_WarnsWhenProxyHeadersAreIgnored(t *testing.T) {

	resolve := func(*http.Request) string { return "10.0.0.1" }

	forwarded := httptest.NewRequest(http.MethodGet, "/sse", nil)
	forwarded.Header.Set("X-Forwarded-For", "203.0.113.9")

	standard := httptest.NewRequest(http.MethodGet, "/sse", nil)
	standard.Header.Set("Forwarded", "for=203.0.113.9")

	plain := httptest.NewRequest(http.MethodGet, "/sse", nil)

	reset := func() { sseProxyHeadersLog.last.Store(0) }
	t.Cleanup(func() { sseProxyHeadersLog.last.Store(time.Now().UnixNano()) })

	// Direct strategy plus proxy headers: warned once, and the answer is still the connecting address
	recorder := recordReports(t)
	reset()
	wrapped := sseClientIP(resolve, func() bool { return true })

	for range 4 {
		require.Equal(t, "10.0.0.1", wrapped(forwarded), "the header is never used for keying")
	}

	require.Equal(t, 1, recorder.count())

	// The standard Forwarded header counts too
	reset()
	require.Equal(t, "10.0.0.1", wrapped(standard))
	require.Equal(t, 2, recorder.count())

	// No proxy headers: nothing to warn about
	reset()
	require.Equal(t, "10.0.0.1", wrapped(plain))
	require.Equal(t, 2, recorder.count())

	// A header strategy is not the direct one: no warning
	reset()
	require.Equal(t, "10.0.0.1", sseClientIP(resolve, func() bool { return false })(forwarded))
	require.Equal(t, 2, recorder.count())
}

// stubDomain is a Domain with a fixed name, address and broker
type stubDomain struct {
	hostname string
	broker   *realtime.Broker
}

func (domain stubDomain) Hostname() string                 { return domain.hostname }
func (domain stubDomain) ClientIP(*http.Request) string    { return "203.0.113.9" }
func (domain stubDomain) ClientIPIsDirect() bool           { return false }
func (domain stubDomain) RealtimeBroker() *realtime.Broker { return domain.broker }

func TestServeDomainSSE_CountsUnderTheDomainsOwnLimits(t *testing.T) {

	broker := realtime.NewBroker(make(chan realtime.Message))
	defer broker.Close()

	one := stubDomain{hostname: "wired-one.sse.test", broker: broker}
	two := stubDomain{hostname: "wired-two.sse.test", broker: broker}
	object := primitive.NewObjectID()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var group sync.WaitGroup

	open := func(domain stubDomain) {
		group.Add(1)
		go func() {
			defer group.Done()
			request := httptest.NewRequest(http.MethodGet, "/sse", nil).WithContext(ctx)
			_ = serveDomainSSE(httptest.NewRecorder(), request, domain, model.NewAuthorization(), object, realtime.TopicAll, fastSSE)
		}()
	}

	// Fill the visitor's allowance on Domain one
	for range maxSSEPerVisitor {
		open(one)
	}

	eventually(t, "domain one holds its places", func() bool { return sseLimitsFor(one.hostname).visitors.held() == maxSSEPerVisitor })
	require.Zero(t, sseLimitsFor(two.hostname).visitors.held())

	// Domain one refuses the next one, with a 429
	recorder := httptest.NewRecorder()
	require.NoError(t, serveDomainSSE(recorder, httptest.NewRequest(http.MethodGet, "/sse", nil), one, model.NewAuthorization(), object, realtime.TopicAll, fastSSE))
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)

	// The same address on Domain two is still served, under Domain two's own limits
	open(two)
	eventually(t, "domain two counts separately", func() bool { return sseLimitsFor(two.hostname).visitors.held() == 1 })
	require.Equal(t, maxSSEPerVisitor, sseLimitsFor(one.hostname).visitors.held())

	cancel()
	group.Wait()
	require.Zero(t, sseLimitsFor(one.hostname).visitors.held())
	require.Zero(t, sseLimitsFor(two.hostname).visitors.held())
}

func TestSSEProcessCeiling_BoundsEveryDomainTogether(t *testing.T) {

	process := &sharedCeiling{limit: 3}
	one, two := newSSELimitsUnder(process), newSSELimitsUnder(process)

	first, ok := one.visitors.acquire(sseOwnerName, "a")
	require.True(t, ok)
	second, ok := two.users.acquire(sseOwnerName, "b")
	require.True(t, ok)
	third, ok := two.visitors.acquire(sseOwnerName, "c")
	require.True(t, ok)

	// Each Domain is far under its own ceilings, but the process is full
	_, ok = one.users.acquire(sseOwnerName, "d")
	require.False(t, ok)
	_, ok = two.visitors.acquire(sseOwnerName, "e")
	require.False(t, ok)
	require.EqualValues(t, 3, process.held.Load())

	// Releasing makes room, and releasing twice gives back only one place
	first()
	first()
	require.EqualValues(t, 2, process.held.Load())

	fourth, ok := two.visitors.acquire(sseOwnerName, "e")
	require.True(t, ok)

	for _, release := range []func(){second, third, fourth} {
		release()
	}

	require.Zero(t, process.held.Load())
	require.Zero(t, one.visitors.held()+one.users.held()+two.visitors.held()+two.users.held())
}

func TestSSEProcessCeiling_RefusalAtADomainCapTakesNoProcessPlace(t *testing.T) {

	process := &sharedCeiling{limit: 100}
	limits := newSSELimitsUnder(process)
	var releases []func()

	for range maxSSEPerVisitor {
		release, ok := limits.visitors.acquire(sseOwnerName, "same")
		require.True(t, ok)
		releases = append(releases, release)
	}

	for range 10 {
		_, ok := limits.visitors.acquire(sseOwnerName, "same")
		require.False(t, ok)
	}

	require.EqualValues(t, maxSSEPerVisitor, process.held.Load(), "refused connections must not leak process places")

	for _, release := range releases {
		release()
	}

	require.Zero(t, process.held.Load())
}

func TestSSEProcessCeiling_HoldsUnderConcurrency(t *testing.T) {

	process := &sharedCeiling{limit: 50}
	limits := newSSELimitsUnder(process)

	var granted, peak atomic.Int64
	var group sync.WaitGroup

	for worker := range 200 {
		group.Add(1)
		go func() {
			defer group.Done()

			release, ok := limits.users.acquire(sseOwnerName, strings.Repeat("x", worker%7+1))

			if !ok {
				return
			}

			now := granted.Add(1)
			for {
				old := peak.Load()
				if now <= old || peak.CompareAndSwap(old, now) {
					break
				}
			}

			time.Sleep(time.Millisecond)
			granted.Add(-1)
			release()
		}()
	}

	group.Wait()
	require.LessOrEqual(t, peak.Load(), int64(50))
	require.Zero(t, process.held.Load())
}

func TestSSEProcessCeiling_IsSizedAboveOneDomainAndSharedByAll(t *testing.T) {

	require.Greater(t, maxSSEProcess, maxSSEUsers+maxSSEVisitors, "one busy Domain must be able to reach its own ceilings")
	require.Same(t, sseProcess, sseLimitsFor("sized.sse.test").users.shared)
	require.Same(t, sseProcess, sseLimitsFor("sized.sse.test").visitors.shared)
}
