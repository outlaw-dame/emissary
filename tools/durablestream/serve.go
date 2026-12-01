package durablestream

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Message is one JSON message in a Log, with the sequence number it was appended under.
// Sequences start at 1 and grow by 1 with every append.
type Message struct {
	Sequence uint64
	Data     json.RawMessage
}

// Batch is the answer to one Log.Read
type Batch struct {
	Messages []Message // in sequence order, every one after the requested position
	Tail     uint64    // sequence of the newest message in the log (0 when nothing was ever appended)
	Earliest uint64    // sequence of the oldest message still retained (0 when none is retained)
}

// Log is an ordered, append-only list of JSON messages that a caller can read by position.
// Read returns up to `limit` messages whose sequence is greater than `after`, together with the
// log's tail and earliest retained sequence. A limit of zero asks for the tail and earliest only.
// The retained messages MUST be contiguous: every sequence from Earliest to Tail is present.
type Log interface {
	Read(ctx context.Context, after uint64, limit int) (Batch, error)
}

// Waker signals that a Log may have grown. Subscribe returns a channel that receives a value
// (or is closed) after an append, and a function that stops the subscription. A Waker may
// signal when nothing changed; a missed signal only costs latency, because live reads also
// re-read the Log every PollInterval.
type Waker interface {
	Subscribe(ctx context.Context) (<-chan struct{}, func())
}

// Options tune Serve. The zero value is usable: every field has a default.
type Options struct {
	StreamID        string           // names the stream inside ETags (defaults to "stream")
	LongPollTimeout time.Duration    // how long a long-poll waits for new data (default 25s)
	SSELifetime     time.Duration    // how long one SSE connection stays open before the client reconnects (default 55s)
	PollInterval    time.Duration    // how often a waiting read re-reads the Log, whatever the Waker says (default 10s)
	BatchLimit      int              // the most messages one response or one SSE event carries (default 100)
	Now             func() time.Time // the clock, for cursors (default time.Now)
}

// cursorEpoch and cursorInterval follow the protocol's defaults for server-generated cursors (section 10.1)
var cursorEpoch = time.Date(2024, time.October, 9, 0, 0, 0, 0, time.UTC)

const cursorInterval = 20 * time.Second

// contentType is the only content type these streams carry: JSON mode (section 9.1)
const contentType = "application/json"

// Serve answers one Durable Streams read request (GET or HEAD) from the Log. The caller has
// already authorized the request. Serve returns an error only when the Log fails before any
// response has been written; every protocol error is answered here with its status code.
func Serve(w http.ResponseWriter, r *http.Request, log Log, waker Waker, options Options) error {

	options = options.withDefaults()
	setCommonHeaders(w.Header())

	// RULE: This server implements the read path only (section 3)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		http.Error(w, "this stream is read-only", http.StatusMethodNotAllowed)
		return nil
	}

	query := r.URL.Query()

	requested, err := parseOffset(query.Get("offset"))

	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return nil
	}

	live := query.Get("live")

	if live != "" && live != "long-poll" && live != "sse" {
		http.Error(w, "live must be long-poll or sse", http.StatusBadRequest)
		return nil
	}

	// HEAD reports the tail and nothing else (section 5.5)
	if r.Method == http.MethodHead {
		return serveHead(w, r, log)
	}

	switch live {

	case "long-poll":
		return serveLongPoll(w, r, log, waker, options, requested)

	case "sse":
		return serveSSE(w, r, log, waker, options, requested)
	}

	return serveCatchUp(w, r, log, options, requested)
}

// withDefaults fills every unset option
func (options Options) withDefaults() Options {

	if options.StreamID == "" {
		options.StreamID = "stream"
	}

	if options.LongPollTimeout <= 0 {
		options.LongPollTimeout = 25 * time.Second
	}

	if options.SSELifetime <= 0 {
		options.SSELifetime = 55 * time.Second
	}

	if options.PollInterval <= 0 {
		options.PollInterval = 10 * time.Second
	}

	if options.BatchLimit <= 0 {
		options.BatchLimit = 100
	}

	if options.Now == nil {
		options.Now = time.Now
	}

	return options
}

// setCommonHeaders writes the headers every response carries. These streams hold one person's
// data, so nothing may be cached by a shared proxy (sections 10.1 and 12.7).
func setCommonHeaders(header http.Header) {
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Cross-Origin-Resource-Policy", "same-origin")
}

/******************************************
 * Read modes
 ******************************************/

// serveHead answers HEAD with the stream's tail offset
func serveHead(w http.ResponseWriter, r *http.Request, log Log) error {

	batch, err := log.Read(r.Context(), 0, 0)

	if err != nil {
		return err
	}

	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Stream-Next-Offset", FormatOffset(batch.Tail))
	w.WriteHeader(http.StatusOK)
	return nil
}

// serveCatchUp answers a GET without "live" with everything available, up to BatchLimit (section 5.6)
func serveCatchUp(w http.ResponseWriter, r *http.Request, log Log, options Options, requested requestedOffset) error {

	after, batch, err := readFrom(r.Context(), log, options, requested)

	if err != nil {
		return err
	}

	if isGone(after, batch) {
		http.Error(w, "offset is no longer available; read from the start", http.StatusGone)
		return nil
	}

	next := nextSequence(after, batch)
	header := w.Header()

	header.Set("Content-Type", contentType)
	header.Set("Stream-Next-Offset", FormatOffset(next))
	header.Set("Stream-Cursor", responseCursor(options, r.URL.Query().Get("cursor")))

	if next >= batch.Tail {
		header.Set("Stream-Up-To-Date", "true")
	}

	// ETags are required on GET, except for offset=now (section 10.1)
	if !requested.now {

		etag := `"` + options.StreamID + ":" + FormatOffset(after) + ":" + FormatOffset(next) + `"`
		header.Set("ETag", etag)

		if matchesETag(r.Header.Get("If-None-Match"), etag) {
			w.WriteHeader(http.StatusNotModified)
			return nil
		}
	}

	w.WriteHeader(http.StatusOK)
	// RULE: A failed write means the client left, and there is nobody left to tell
	_, _ = w.Write(jsonArray(batch.Messages))
	return nil
}

// serveLongPoll answers at once when data is waiting, and otherwise waits up to LongPollTimeout
// for some to arrive (section 5.7)
func serveLongPoll(w http.ResponseWriter, r *http.Request, log Log, waker Waker, options Options, requested requestedOffset) error {

	ctx, cancel := context.WithTimeout(r.Context(), options.LongPollTimeout)
	defer cancel()

	// RULE: Subscribe before the first read, so an append between the read and the wait still wakes us
	wake, stop := subscribe(ctx, waker)
	defer stop()

	after, batch, err := readFrom(ctx, log, options, requested)

	if err != nil {
		return err
	}

	if isGone(after, batch) {
		http.Error(w, "offset is no longer available; read from the start", http.StatusGone)
		return nil
	}

	ticker := time.NewTicker(options.PollInterval)
	defer ticker.Stop()

	for len(batch.Messages) == 0 {

		select {

		case <-ctx.Done():

			// RULE: The client hung up, so there is nobody to answer
			if r.Context().Err() != nil {
				return nil
			}

			// The timeout expired with no new data: 204, with the tail (section 5.7)
			header := w.Header()
			header.Set("Stream-Next-Offset", FormatOffset(nextSequence(after, batch)))
			header.Set("Stream-Up-To-Date", "true")
			header.Set("Stream-Cursor", responseCursor(options, r.URL.Query().Get("cursor")))
			w.WriteHeader(http.StatusNoContent)
			return nil

		case <-wake:
		case <-ticker.C:
		}

		if batch, err = log.Read(ctx, after, options.BatchLimit); err != nil {

			if ctx.Err() != nil {
				continue // the deadline arrived during the read; the next pass answers 204
			}

			return err
		}

		// RULE: Retention can overtake a waiting reader: more appends than the log keeps can land
		// between two reads, or the log can be reset behind it. Answering 200 then would skip the
		// dropped entries without a word, so check again after every read, as before the wait.
		if isGone(after, batch) {
			http.Error(w, "offset is no longer available; read from the start", http.StatusGone)
			return nil
		}
	}

	next := nextSequence(after, batch)
	header := w.Header()

	header.Set("Content-Type", contentType)
	header.Set("Stream-Next-Offset", FormatOffset(next))
	header.Set("Stream-Cursor", responseCursor(options, r.URL.Query().Get("cursor")))

	if next >= batch.Tail {
		header.Set("Stream-Up-To-Date", "true")
	}

	w.WriteHeader(http.StatusOK)
	// RULE: A failed write means the client left, and there is nobody left to tell
	_, _ = w.Write(jsonArray(batch.Messages))
	return nil
}

// serveSSE streams "data" and "control" events for SSELifetime, then closes so the client
// reconnects from its last streamNextOffset (section 5.8)
func serveSSE(w http.ResponseWriter, r *http.Request, log Log, waker Waker, options Options, requested requestedOffset) error {

	flusher, ok := w.(http.Flusher)

	if !ok {
		return errors.New("durablestream: the response writer cannot stream")
	}

	ctx, cancel := context.WithTimeout(r.Context(), options.SSELifetime)
	defer cancel()

	// RULE: Subscribe before the first read, so an append between the read and the wait still wakes us
	wake, stop := subscribe(ctx, waker)
	defer stop()

	after, batch, err := readFrom(ctx, log, options, requested)

	if err != nil {
		return err
	}

	if isGone(after, batch) {
		http.Error(w, "offset is no longer available; read from the start", http.StatusGone)
		return nil
	}

	header := w.Header()
	header.Set("Content-Type", "text/event-stream")
	header.Set("X-Accel-Buffering", "no") // ask nginx-style proxies not to hold events back
	w.WriteHeader(http.StatusOK)

	ticker := time.NewTicker(options.PollInterval)
	defer ticker.Stop()

	clientCursor := r.URL.Query().Get("cursor")

	for {

		// Send whatever this read found, then a control event (one follows every data event)
		next := nextSequence(after, batch)
		upToDate := next >= batch.Tail

		if len(batch.Messages) > 0 {
			if _, err := fmt.Fprintf(w, "event: data\ndata: %s\n\n", jsonArray(batch.Messages)); err != nil {
				return nil // the client left
			}
		}

		if err := writeControl(w, next, responseCursor(options, clientCursor), upToDate); err != nil {
			return nil // the client left
		}

		flusher.Flush()
		after = next

		// Keep reading without waiting while the client is behind
		for upToDate {

			select {

			case <-ctx.Done():
				return nil // lifetime over, or the client left: the client reconnects from `after`

			case <-wake:

			case <-ticker.C:

				// A comment keeps idle proxies from closing a quiet connection
				if _, err := w.Write([]byte(": keep-alive\n\n")); err != nil {
					return nil // the client left
				}

				flusher.Flush()
			}

			if batch, err = log.Read(ctx, after, options.BatchLimit); err != nil {

				if ctx.Err() != nil {
					return nil
				}

				return err
			}

			// A log reset behind this reader has no new messages to wake it, so check here too, or
			// the reader waits out its lifetime before its reconnect hears the 410
			if isGone(after, batch) {
				return nil
			}

			if len(batch.Messages) > 0 {
				break
			}
		}

		if !upToDate {
			if batch, err = log.Read(ctx, after, options.BatchLimit); err != nil {

				if ctx.Err() != nil {
					return nil
				}

				return err
			}
		}

		// RULE: Retention can only drop what this reader already passed while it keeps up; a reader
		// that fell further behind than the retention window must start over.
		if isGone(after, batch) {
			return nil
		}
	}
}

/******************************************
 * Helpers
 ******************************************/

// readFrom resolves the requested offset to a position and reads the first batch from there
func readFrom(ctx context.Context, log Log, options Options, requested requestedOffset) (uint64, Batch, error) {

	// "now" starts at the current tail, so the first read returns no history (section 8)
	if requested.now {

		batch, err := log.Read(ctx, 0, 0)

		if err != nil {
			return 0, Batch{}, err
		}

		return batch.Tail, Batch{Tail: batch.Tail, Earliest: batch.Earliest}, nil
	}

	batch, err := log.Read(ctx, requested.after, options.BatchLimit)
	return requested.after, batch, err
}

// isGone reports whether a reader at `after` can no longer be served: either the messages it has
// not seen were dropped by retention, or it holds an offset past the tail (a log that was reset).
func isGone(after uint64, batch Batch) bool {

	if after > batch.Tail {
		return true
	}

	return batch.Earliest > 0 && after+1 < batch.Earliest
}

// nextSequence is the position after the last message in the batch, or `after` when it is empty
func nextSequence(after uint64, batch Batch) uint64 {

	if count := len(batch.Messages); count > 0 {
		return batch.Messages[count-1].Sequence
	}

	return after
}

// jsonArray writes the messages as one compact JSON array on one line. Compacting guarantees that
// no message carries a newline, which an SSE "data:" line cannot hold.
func jsonArray(messages []Message) []byte {

	var buffer bytes.Buffer
	buffer.WriteByte('[')

	written := 0

	for _, message := range messages {

		start := buffer.Len()

		if written > 0 {
			buffer.WriteByte(',')
		}

		// RULE: A message that is not valid JSON is left out, rather than corrupting the whole array
		if err := json.Compact(&buffer, message.Data); err != nil {
			buffer.Truncate(start)
			continue
		}

		written++
	}

	buffer.WriteByte(']')
	return buffer.Bytes()
}

// writeControl writes one SSE control event (section 5.8)
func writeControl(w http.ResponseWriter, next uint64, cursor string, upToDate bool) error {

	control := struct {
		StreamNextOffset string `json:"streamNextOffset"`
		StreamCursor     string `json:"streamCursor"`
		UpToDate         bool   `json:"upToDate,omitempty"`
	}{
		StreamNextOffset: FormatOffset(next),
		StreamCursor:     cursor,
		UpToDate:         upToDate,
	}

	encoded, err := json.Marshal(control)

	if err != nil {
		return err
	}

	_, err = fmt.Fprintf(w, "event: control\ndata: %s\n\n", encoded)
	return err
}

// responseCursor returns the cursor for a live response: the current 20-second interval, and
// always past the cursor the client echoed, so a cached empty answer can never loop (section 10.1)
func responseCursor(options Options, clientCursor string) string {

	current := uint64(0)

	if elapsed := options.Now().Sub(cursorEpoch); elapsed > 0 {
		current = uint64(elapsed / cursorInterval)
	}

	if echoed, err := strconv.ParseUint(clientCursor, 10, 64); err == nil && echoed >= current {
		current = echoed + 1
	}

	return strconv.FormatUint(current, 10)
}

// subscribe opens the Waker's subscription, or returns a channel that never fires when there is none
func subscribe(ctx context.Context, waker Waker) (<-chan struct{}, func()) {

	if waker == nil {
		return nil, func() {}
	}

	return waker.Subscribe(ctx)
}

// matchesETag reports whether an If-None-Match header names the ETag
func matchesETag(ifNoneMatch string, etag string) bool {

	for _, candidate := range strings.Split(ifNoneMatch, ",") {

		candidate = strings.TrimSpace(candidate)

		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == etag {
			return true
		}
	}

	return false
}
