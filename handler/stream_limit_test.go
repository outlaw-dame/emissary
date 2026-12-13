package handler

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestLiveStreams_CapsEachOwnerAndStreamSeparately(t *testing.T) {

	streams := newLiveStreams(2)
	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()

	first, ok := streams.acquire("notifications", alice)
	require.True(t, ok)

	_, ok = streams.acquire("notifications", alice)
	require.True(t, ok)

	_, ok = streams.acquire("notifications", alice)
	require.False(t, ok, "a third read of the same stream is refused")

	_, ok = streams.acquire("conversations", alice)
	require.True(t, ok, "another stream has its own count")

	_, ok = streams.acquire("notifications", bob)
	require.True(t, ok, "another owner has their own count")

	first()
	first() // giving a place back twice must not free a second one

	_, ok = streams.acquire("notifications", alice)
	require.True(t, ok, "a released place can be taken again")

	_, ok = streams.acquire("notifications", alice)
	require.False(t, ok, "and only the one place was freed")
}

func TestLiveStreams_ForgetsOwnersWhoLetGo(t *testing.T) {

	streams := newLiveStreams(2)
	release, ok := streams.acquire("access", primitive.NewObjectID())
	require.True(t, ok)

	release()
	require.Empty(t, streams.open, "an idle owner leaves nothing behind")
}

func TestLiveStreams_HoldsUnderRace(t *testing.T) {

	streams := newLiveStreams(5)
	owner := primitive.NewObjectID()

	var wait sync.WaitGroup
	var granted sync.Map

	for index := range 50 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			if _, ok := streams.acquire("notifications", owner); ok {
				granted.Store(index, true)
			}
		}()
	}

	wait.Wait()

	count := 0
	granted.Range(func(_, _ any) bool { count++; return true })
	require.Equal(t, 5, count)
}

func TestHoldLiveStream(t *testing.T) {

	owner := primitive.NewObjectID()
	stream := "test-" + owner.Hex()

	read := func(method string, target string) (*httptest.ResponseRecorder, func(), bool) {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(method, target, nil)
		release, refused := holdLiveStream(recorder, request, stream, owner)
		return recorder, release, refused
	}

	var releases []func()

	for range maxLiveStreamsPerOwner {
		_, release, refused := read(http.MethodGet, "/@me/streams/x?live=sse")
		require.False(t, refused)
		releases = append(releases, release)
	}

	recorder, _, refused := read(http.MethodGet, "/@me/streams/x?live=long-poll")
	require.True(t, refused)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
	require.Equal(t, "5", recorder.Header().Get("Retry-After"))
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))

	// A catch-up read and a HEAD answer at once, so they are never refused and take no place
	_, _, refused = read(http.MethodGet, "/@me/streams/x?offset=-1")
	require.False(t, refused)

	_, _, refused = read(http.MethodHead, "/@me/streams/x?live=sse")
	require.False(t, refused)

	// Letting go frees the place
	releases[0]()

	_, release, refused := read(http.MethodGet, "/@me/streams/x?live=sse")
	require.False(t, refused)

	release()

	for _, release := range releases[1:] {
		release()
	}
}
