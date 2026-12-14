package handler

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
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

	request := httptest.NewRequest(http.MethodGet, "/@me/sse", nil)
	request.Header.Set("X-Forwarded-For", "6.6.6.6") // must never be consulted directly
	clientIP := func(*http.Request) string { return "203.0.113.9" }

	userID := primitive.NewObjectID()
	signedIn := model.NewAuthorization()
	signedIn.UserID = userID

	limiter, owner := sseLimitFor(signedIn, request, clientIP)
	require.Same(t, sseUsers, limiter)
	require.Equal(t, userID.Hex(), owner, "a signed-in user is counted by user ID, not by address")

	otherUser := model.NewAuthorization()
	otherUser.UserID = primitive.NewObjectID()
	_, otherOwner := sseLimitFor(otherUser, request, clientIP)
	require.NotEqual(t, owner, otherOwner, "users do not share a bucket")

	limiter, owner = sseLimitFor(model.NewAuthorization(), request, clientIP)
	require.Same(t, sseVisitors, limiter)
	require.Equal(t, "203.0.113.9", owner, "visitors are counted by the resolved client IP")

	// Taking a place as a signed-in user leaves the anonymous count alone
	before := sseVisitors.held()
	userLimiter, userOwner := sseLimitFor(signedIn, request, clientIP)
	release, ok := userLimiter.acquire(sseOwnerName, userOwner)
	require.True(t, ok)
	require.Equal(t, before, sseVisitors.held())
	release()
}

func TestSSELimits_VisitorsAreTighterThanUsers(t *testing.T) {
	require.Less(t, maxSSEVisitors, maxSSEUsers, "anonymous visitors must not be able to crowd out signed-in users")
	require.Less(t, maxSSEPerVisitor, maxSSEPerUser)
}
