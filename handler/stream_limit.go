package handler

import (
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"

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

// liveStreams counts open long-lived reads by owner and by name.  It is kept per process, like the broker the
// reads wait on, so every cap is per server.  Durable Streams count per owner and stream (owners are User or
// Identity IDs in hex), and the browser SSE routes count per owner under one shared name (owners are User IDs,
// or client IPs for anonymous visitors).
type liveStreams struct {
	mutex   sync.Mutex
	open    map[liveStreamKey]int
	total   int // places held right now, across every owner
	limit   int // most places one owner may hold on one stream
	ceiling int // most places held across all owners together; 0 means no ceiling

	// shared is an optional ceiling that several limiters count against together, so places held under
	// different limiters add up toward one bound.  nil means none.
	shared *sharedCeiling
}

// sharedCeiling is one counter that many limiters draw from, to bound a total none of them can see on its
// own, such as the connections of every Domain in one process.
type sharedCeiling struct {
	limit int64
	held  atomic.Int64
}

// take claims one place, and returns false (claiming nothing) when the ceiling is full
func (ceiling *sharedCeiling) take() bool {
	for {
		current := ceiling.held.Load()

		if current >= ceiling.limit {
			return false
		}

		if ceiling.held.CompareAndSwap(current, current+1) {
			return true
		}
	}
}

// give returns one place claimed by take
func (ceiling *sharedCeiling) give() {
	ceiling.held.Add(-1)
}

// liveStreamKey names one owner's reads of one stream
type liveStreamKey struct {
	stream string
	owner  string
}

func newLiveStreams(limit int, ceiling int) *liveStreams {
	return &liveStreams{open: make(map[liveStreamKey]int), limit: limit, ceiling: ceiling}
}

// acquire takes one place for this owner on this stream.  It returns the function that gives the place back,
// which is safe to call more than once, or false when the owner already holds the most they may, or when the
// ceiling across all owners has been reached.
func (streams *liveStreams) acquire(stream string, owner string) (func(), bool) {

	key := liveStreamKey{stream: stream, owner: owner}

	streams.mutex.Lock()
	defer streams.mutex.Unlock()

	if streams.open[key] >= streams.limit {
		return nil, false
	}

	if streams.ceiling > 0 && streams.total >= streams.ceiling {
		return nil, false
	}

	// The shared ceiling is claimed last, so a refusal above never leaves a place claimed
	if streams.shared != nil && !streams.shared.take() {
		return nil, false
	}

	streams.open[key]++
	streams.total++

	var once sync.Once

	return func() {
		once.Do(func() {
			streams.mutex.Lock()
			defer streams.mutex.Unlock()

			streams.total--

			if streams.shared != nil {
				streams.shared.give()
			}

			if streams.open[key] <= 1 {
				delete(streams.open, key)
				return
			}

			streams.open[key]--
		})
	}, true
}

// refuseTooManyStreams answers a read that was turned away at a cap: 429, told to wait, and never cached.
func refuseTooManyStreams(writer http.ResponseWriter, retryAfter int, message string) {
	writer.Header().Set("Cache-Control", "no-store")
	writer.Header().Set("Retry-After", strconv.Itoa(retryAfter))
	http.Error(writer, message, http.StatusTooManyRequests)
}

// streamReaders holds the open reads of every Durable Stream this process serves
var streamReaders = newLiveStreams(maxLiveStreamsPerOwner, 0)

// serveLiveStream serves one Durable Stream read for one owner, under the per-owner cap.  A read that waits
// (long-poll or SSE) holds a place for as long as it is served, and gives it back however serving ends: a normal
// return, an error, or a panic.  A catch-up read or HEAD answers at once, so it takes no place.  When the owner
// is at the cap it answers 429 itself and returns nil.  Every stream handler goes through here, so the release
// is written, and tested, once.
func serveLiveStream(writer http.ResponseWriter, request *http.Request, streams *liveStreams, stream string, ownerID primitive.ObjectID, log durablestream.Log, waker durablestream.Waker) error {

	if request.URL.Query().Get("live") != "" && request.Method != http.MethodHead {

		release, ok := streams.acquire(stream, ownerID.Hex())

		if !ok {
			refuseTooManyStreams(writer, liveStreamRetryAfter, "too many open reads of this stream")
			return nil
		}

		defer release()
	}

	return durablestream.Serve(writer, request, log, waker, durablestream.Options{StreamID: stream})
}
