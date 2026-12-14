package handler

import (
	"net/http"
	"strconv"
	"sync"

	"github.com/EmissarySocial/emissary/tools/durablestream"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// maxLiveStreamsPerOwner is how many long-poll or SSE reads one User (or Identity) may hold open on one stream
// at a time, on one server.  Each open read holds a broker client and re-reads the log every ten seconds, so
// without a cap one session could open thousands.  A browser holds one per tab, and a stream read lasts under a
// minute, so twenty is far more than a person needs.
const maxLiveStreamsPerOwner = 20

// liveStreamRetryAfter is the number of seconds a refused reader is told to wait
const liveStreamRetryAfter = 5

// liveStreams counts the open reads of each stream by owner.  It is kept per process, like the broker the
// reads wait on, so the cap is per server.
type liveStreams struct {
	mutex sync.Mutex
	open  map[liveStreamKey]int
	limit int
}

// liveStreamKey names one owner's reads of one stream
type liveStreamKey struct {
	stream  string
	ownerID primitive.ObjectID
}

func newLiveStreams(limit int) *liveStreams {
	return &liveStreams{open: make(map[liveStreamKey]int), limit: limit}
}

// acquire takes one place for this owner on this stream.  It returns the function that gives the place back,
// which is safe to call more than once, or false when the owner already holds the most they may.
func (streams *liveStreams) acquire(stream string, ownerID primitive.ObjectID) (func(), bool) {

	key := liveStreamKey{stream: stream, ownerID: ownerID}

	streams.mutex.Lock()
	defer streams.mutex.Unlock()

	if streams.open[key] >= streams.limit {
		return nil, false
	}

	streams.open[key]++

	var once sync.Once

	return func() {
		once.Do(func() {
			streams.mutex.Lock()
			defer streams.mutex.Unlock()

			if streams.open[key] <= 1 {
				delete(streams.open, key)
				return
			}

			streams.open[key]--
		})
	}, true
}

// streamReaders holds the open reads of every Durable Stream this process serves
var streamReaders = newLiveStreams(maxLiveStreamsPerOwner)

// serveLiveStream serves one Durable Stream read for one owner, under the per-owner cap.  A read that waits
// (long-poll or SSE) holds a place for as long as it is served, and gives it back however serving ends: a normal
// return, an error, or a panic.  A catch-up read or HEAD answers at once, so it takes no place.  When the owner
// is at the cap it answers 429 itself and returns nil.  Every stream handler goes through here, so the release
// is written, and tested, once.
func serveLiveStream(writer http.ResponseWriter, request *http.Request, streams *liveStreams, stream string, ownerID primitive.ObjectID, log durablestream.Log, waker durablestream.Waker) error {

	if request.URL.Query().Get("live") != "" && request.Method != http.MethodHead {

		release, ok := streams.acquire(stream, ownerID)

		if !ok {
			writer.Header().Set("Cache-Control", "no-store")
			writer.Header().Set("Retry-After", strconv.Itoa(liveStreamRetryAfter))
			http.Error(writer, "too many open reads of this stream", http.StatusTooManyRequests)
			return nil
		}

		defer release()
	}

	return durablestream.Serve(writer, request, log, waker, durablestream.Options{StreamID: stream})
}
