package handler

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/tools/durablestream"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestLiveStreams_CapsEachOwnerAndStreamSeparately(t *testing.T) {

	streams := newLiveStreams(2, 0)
	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()

	first, ok := streams.acquire("notifications", alice.Hex())
	require.True(t, ok)

	_, ok = streams.acquire("notifications", alice.Hex())
	require.True(t, ok)

	_, ok = streams.acquire("notifications", alice.Hex())
	require.False(t, ok, "a third read of the same stream is refused")

	_, ok = streams.acquire("conversations", alice.Hex())
	require.True(t, ok, "another stream has its own count")

	_, ok = streams.acquire("notifications", bob.Hex())
	require.True(t, ok, "another owner has their own count")

	first()
	first() // giving a place back twice must not free a second one

	_, ok = streams.acquire("notifications", alice.Hex())
	require.True(t, ok, "a released place can be taken again")

	_, ok = streams.acquire("notifications", alice.Hex())
	require.False(t, ok, "and only the one place was freed")
}

func TestLiveStreams_ForgetsOwnersWhoLetGo(t *testing.T) {

	streams := newLiveStreams(2, 0)
	release, ok := streams.acquire("access", primitive.NewObjectID().Hex())
	require.True(t, ok)

	release()
	require.Empty(t, streams.open, "an idle owner leaves nothing behind")
}

func TestLiveStreams_HoldsUnderRace(t *testing.T) {

	streams := newLiveStreams(5, 0)
	owner := primitive.NewObjectID()

	var wait sync.WaitGroup
	var granted sync.Map

	for index := range 50 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, ok := streams.acquire("notifications", owner.Hex()); ok {
				granted.Store(index, true)
			}
		}()
	}

	wait.Wait()

	count := 0
	granted.Range(func(_, _ any) bool { count++; return true })
	require.Equal(t, 5, count)
}

// probeLog is a durablestream.Log that records how many places its owner held while it was being read, and can
// fail or panic on demand
type probeLog struct {
	streams *liveStreams
	stream  string
	owner   primitive.ObjectID
	held    int
	fail    error
	panics  bool
}

func (log *probeLog) Read(_ context.Context, _ uint64, _ int) (durablestream.Batch, error) {

	log.held = log.streams.open[liveStreamKey{stream: log.stream, owner: log.owner.Hex()}]

	if log.panics {
		panic("connection torn down mid-read")
	}

	// One message past offset 0, so a live read answers at once instead of waiting out its timeout
	return durablestream.Batch{Tail: 1, Earliest: 1, Messages: []durablestream.Message{{Sequence: 1, Data: []byte(`{}`)}}}, log.fail
}

// noWaker never wakes a reader
type noWaker struct{}

func (noWaker) Subscribe(context.Context) (<-chan struct{}, func()) {
	return make(chan struct{}), func() {}
}

func (streams *liveStreams) heldBy(stream string, owner primitive.ObjectID) int {
	streams.mutex.Lock()
	defer streams.mutex.Unlock()
	return streams.open[liveStreamKey{stream: stream, owner: owner.Hex()}]
}

func serveProbe(streams *liveStreams, owner primitive.ObjectID, log *probeLog, target string, method string) (*httptest.ResponseRecorder, error) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(method, target, nil)
	return recorder, serveLiveStream(recorder, request, streams, log.stream, owner, log, noWaker{})
}

func newProbe(streams *liveStreams, owner primitive.ObjectID) *probeLog {
	return &probeLog{streams: streams, stream: "probe", owner: owner}
}

func TestServeLiveStream_ReleasesThePlace(t *testing.T) {

	const live = "/s?live=long-poll"

	t.Run("normal return", func(t *testing.T) {
		streams, owner := newLiveStreams(2, 0), primitive.NewObjectID()
		log := newProbe(streams, owner)

		// the place is held during the read and given back after it
		_, err := serveProbe(streams, owner, log, live, http.MethodGet)
		require.NoError(t, err)
		require.Equal(t, 1, log.held, "a live read holds a place while it is served")
		require.Zero(t, streams.heldBy("probe", owner), "and gives it back")
	})

	t.Run("early error return", func(t *testing.T) {
		streams, owner := newLiveStreams(2, 0), primitive.NewObjectID()
		log := newProbe(streams, owner)
		log.fail = errors.New("database is down")

		_, err := serveProbe(streams, owner, log, live, http.MethodGet)
		require.Error(t, err)
		require.Equal(t, 1, log.held)
		require.Zero(t, streams.heldBy("probe", owner), "a failed read gives its place back")
	})

	t.Run("panic", func(t *testing.T) {
		streams, owner := newLiveStreams(2, 0), primitive.NewObjectID()
		log := newProbe(streams, owner)
		log.panics = true

		require.Panics(t, func() { _, _ = serveProbe(streams, owner, log, live, http.MethodGet) })
		require.Equal(t, 1, log.held)
		require.Zero(t, streams.heldBy("probe", owner), "a panic unwinding through the read gives its place back")
	})

	t.Run("abandoned by the client", func(t *testing.T) {
		streams, owner := newLiveStreams(2, 0), primitive.NewObjectID()
		log := newProbe(streams, owner)
		log.fail = context.Canceled

		_, _ = serveProbe(streams, owner, log, live, http.MethodGet)
		require.Zero(t, streams.heldBy("probe", owner))
	})
}

func TestServeLiveStream_RefusesAtTheCap(t *testing.T) {

	streams, owner := newLiveStreams(2, 0), primitive.NewObjectID()

	for range 2 {
		_, ok := streams.acquire("probe", owner.Hex())
		require.True(t, ok)
	}

	log := newProbe(streams, owner)
	log.held = -1

	recorder, err := serveProbe(streams, owner, log, "/s?live=sse", http.MethodGet)
	require.NoError(t, err)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, "5", recorder.Header().Get("Retry-After"))
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Equal(t, -1, log.held, "a refused read never touches the log")
	require.Equal(t, 2, streams.heldBy("probe", owner), "and does not free or take a place")

	// A catch-up read and a HEAD answer at once, so they are not refused and take no place
	for _, test := range []struct{ method, target string }{
		{http.MethodGet, "/s?offset=-1"},
		{http.MethodHead, "/s?live=sse"},
	} {
		log := newProbe(streams, owner)
		recorder, err := serveProbe(streams, owner, log, test.target, test.method)
		require.NoError(t, err)
		require.NotEqual(t, http.StatusTooManyRequests, recorder.Code)
		require.Equal(t, 2, streams.heldBy("probe", owner))
	}
}

func TestServeLiveStream_UsersNeverShareACounter(t *testing.T) {

	streams := newLiveStreams(1, 0)
	alice, bob := primitive.NewObjectID(), primitive.NewObjectID()

	_, ok := streams.acquire("probe", alice.Hex())
	require.True(t, ok)

	// Alice is at her cap; Bob is served, and his place is counted against him alone
	log := newProbe(streams, bob)
	recorder, err := serveProbe(streams, bob, log, "/s?live=long-poll", http.MethodGet)
	require.NoError(t, err)
	require.NotEqual(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, 1, log.held)
	require.Equal(t, 1, streams.heldBy("probe", alice), "Bob's read left Alice's place alone")
	require.Zero(t, streams.heldBy("probe", bob))

	// and Alice is still refused
	recorder, err = serveProbe(streams, alice, newProbe(streams, alice), "/s?live=long-poll", http.MethodGet)
	require.NoError(t, err)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
}

func TestLiveStreams_CeilingCapsAllOwnersTogether(t *testing.T) {

	streams := newLiveStreams(5, 3)

	var releases []func()

	for _, owner := range []string{"a", "b", "c"} {
		release, ok := streams.acquire("sse", owner)
		require.True(t, ok)
		releases = append(releases, release)
	}

	_, ok := streams.acquire("sse", "d")
	require.False(t, ok, "a new owner is refused once the ceiling is reached")

	_, ok = streams.acquire("sse", "a")
	require.False(t, ok, "so is an owner who is under their own cap")

	releases[0]()
	releases[0]() // a second call must not free a second place

	release, ok := streams.acquire("sse", "d")
	require.True(t, ok, "a released place is available to anyone")
	release()

	_, ok = streams.acquire("sse", "e")
	require.True(t, ok)
	_, ok = streams.acquire("sse", "f")
	require.False(t, ok, "and the ceiling counts exactly the places held")
}
