package durablestream

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

/******************************************
 * Test doubles
 ******************************************/

// memoryLog is a Log held in memory, keeping at most `retain` messages
type memoryLog struct {
	mutex    sync.Mutex
	messages []Message
	tail     uint64
	retain   int
	wakers   []chan struct{}
}

func newMemoryLog(retain int) *memoryLog {
	return &memoryLog{retain: retain}
}

// append adds messages and wakes every subscriber
func (log *memoryLog) append(values ...string) {

	log.mutex.Lock()

	for _, value := range values {
		log.tail++
		log.messages = append(log.messages, Message{Sequence: log.tail, Data: json.RawMessage(value)})
	}

	if log.retain > 0 && len(log.messages) > log.retain {
		log.messages = log.messages[len(log.messages)-log.retain:]
	}

	wakers := append([]chan struct{}{}, log.wakers...)
	log.mutex.Unlock()

	for _, wake := range wakers {
		select {
		case wake <- struct{}{}:
		default:
		}
	}
}

func (log *memoryLog) Read(_ context.Context, after uint64, limit int) (Batch, error) {

	log.mutex.Lock()
	defer log.mutex.Unlock()

	result := Batch{Tail: log.tail}

	if len(log.messages) > 0 {
		result.Earliest = log.messages[0].Sequence
	}

	for _, message := range log.messages {

		if len(result.Messages) >= limit {
			break
		}

		if message.Sequence > after {
			result.Messages = append(result.Messages, message)
		}
	}

	return result, nil
}

func (log *memoryLog) Subscribe(_ context.Context) (<-chan struct{}, func()) {

	wake := make(chan struct{}, 1)

	log.mutex.Lock()
	log.wakers = append(log.wakers, wake)
	log.mutex.Unlock()

	return wake, func() {}
}

// get runs one request against Serve and returns the recorded response
func get(t *testing.T, log *memoryLog, target string, options Options, header ...string) *httptest.ResponseRecorder {

	t.Helper()

	request := httptest.NewRequest(http.MethodGet, target, nil)

	for index := 0; index+1 < len(header); index += 2 {
		request.Header.Set(header[index], header[index+1])
	}

	recorder := httptest.NewRecorder()

	if err := Serve(recorder, request, log, log, options); err != nil {
		t.Fatalf("Serve returned an error: %v", err)
	}

	return recorder
}

/******************************************
 * Offsets
 ******************************************/

func TestFormatOffset_SortsLikeNumbers(t *testing.T) {

	values := []uint64{0, 1, 9, 10, 99, 100, 18446744073709551615}

	for index := 1; index < len(values); index++ {

		before, after := FormatOffset(values[index-1]), FormatOffset(values[index])

		if before >= after {
			t.Errorf("%q should sort before %q", before, after)
		}

		if len(after) != offsetWidth {
			t.Errorf("%q should be %d characters", after, offsetWidth)
		}
	}
}

func TestParseOffset(t *testing.T) {

	for _, value := range []string{"", "-1"} {
		if parsed, err := parseOffset(value); err != nil || parsed.after != 0 || parsed.now {
			t.Errorf("%q should mean the start, got %+v, %v", value, parsed, err)
		}
	}

	if parsed, err := parseOffset("now"); err != nil || !parsed.now {
		t.Errorf(`"now" should mean the tail, got %+v, %v`, parsed, err)
	}

	if parsed, err := parseOffset(FormatOffset(42)); err != nil || parsed.after != 42 {
		t.Errorf("a minted offset should round-trip, got %+v, %v", parsed, err)
	}

	// Every other spelling is refused, so one position never has two offsets
	for _, value := range []string{"42", "0000000000000000004x", "+0000000000000000042", "99999999999999999999", "00000000000000000042 "} {
		if _, err := parseOffset(value); err == nil {
			t.Errorf("%q should be refused", value)
		}
	}
}

func TestOffsets_NeverMintTheSentinels(t *testing.T) {

	for _, sequence := range []uint64{0, 1, 1 << 40} {
		if offset := FormatOffset(sequence); offset == OffsetStart || offset == OffsetNow {
			t.Errorf("FormatOffset(%d) produced a sentinel", sequence)
		}
	}
}

/******************************************
 * Catch-up reads
 ******************************************/

func TestCatchUp_FromTheStart(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`{"n":1}`, `{ "n" : 2 }`)

	response := get(t, log, "/s?offset=-1", Options{})

	if response.Code != http.StatusOK {
		t.Fatalf("status %d", response.Code)
	}

	if body := response.Body.String(); body != `[{"n":1},{"n":2}]` {
		t.Errorf("body %s", body)
	}

	header := response.Header()

	if got := header.Get("Stream-Next-Offset"); got != FormatOffset(2) {
		t.Errorf("Stream-Next-Offset %q", got)
	}

	if header.Get("Stream-Up-To-Date") != "true" {
		t.Error("a read to the tail must say Stream-Up-To-Date")
	}

	if header.Get("Content-Type") != "application/json" || header.Get("Cache-Control") != "no-store" || header.Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("headers %v", header)
	}

	if header.Get("ETag") == "" {
		t.Error("GET must carry an ETag")
	}
}

func TestCatchUp_ResumesFromAnOffset(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`, `3`)

	response := get(t, log, "/s?offset="+FormatOffset(2), Options{})

	if body := response.Body.String(); body != `[3]` {
		t.Errorf("body %s", body)
	}
}

func TestCatchUp_ChunksAtTheBatchLimit(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`, `3`)

	response := get(t, log, "/s", Options{BatchLimit: 2})

	if body := response.Body.String(); body != `[1,2]` {
		t.Errorf("body %s", body)
	}

	if response.Header().Get("Stream-Up-To-Date") != "" {
		t.Error("a partial read must not say Stream-Up-To-Date")
	}

	if got := response.Header().Get("Stream-Next-Offset"); got != FormatOffset(2) {
		t.Errorf("Stream-Next-Offset %q", got)
	}
}

func TestCatchUp_AtTheTailIsAnEmptyArray(t *testing.T) {

	log := newMemoryLog(0)

	response := get(t, log, "/s", Options{})

	if response.Code != http.StatusOK || response.Body.String() != `[]` {
		t.Errorf("status %d body %s", response.Code, response.Body.String())
	}

	if got := response.Header().Get("Stream-Next-Offset"); got != FormatOffset(0) {
		t.Errorf("Stream-Next-Offset %q", got)
	}
}

func TestCatchUp_NowSkipsHistory(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`)

	response := get(t, log, "/s?offset=now", Options{})

	if response.Body.String() != `[]` || response.Header().Get("Stream-Next-Offset") != FormatOffset(2) {
		t.Errorf("body %s next %s", response.Body.String(), response.Header().Get("Stream-Next-Offset"))
	}

	if response.Header().Get("ETag") != "" {
		t.Error("offset=now must not carry an ETag")
	}
}

func TestCatchUp_IfNoneMatch(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`)

	first := get(t, log, "/s", Options{})
	second := get(t, log, "/s", Options{}, "If-None-Match", first.Header().Get("ETag"))

	if second.Code != http.StatusNotModified || second.Body.Len() != 0 {
		t.Errorf("status %d body %q", second.Code, second.Body.String())
	}

	// A new append changes the ETag, so the same request is answered again
	log.append(`2`)

	third := get(t, log, "/s", Options{}, "If-None-Match", first.Header().Get("ETag"))

	if third.Code != http.StatusOK {
		t.Errorf("status %d", third.Code)
	}
}

func TestCatchUp_GoneBehindRetention(t *testing.T) {

	log := newMemoryLog(2)
	log.append(`1`, `2`, `3`, `4`) // keeps 3 and 4

	if code := get(t, log, "/s?offset="+FormatOffset(1), Options{}).Code; code != http.StatusGone {
		t.Errorf("a reader behind retention should get 410, got %d", code)
	}

	if code := get(t, log, "/s?offset="+FormatOffset(2), Options{}).Code; code != http.StatusOK {
		t.Errorf("a reader just before the earliest message should get 200, got %d", code)
	}

	// The start of the stream is gone too, once anything was dropped
	if code := get(t, log, "/s?offset=-1", Options{}).Code; code != http.StatusGone {
		t.Errorf("reading from the start after a drop should get 410, got %d", code)
	}
}

func TestCatchUp_GonePastTheTail(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`)

	if code := get(t, log, "/s?offset="+FormatOffset(5), Options{}).Code; code != http.StatusGone {
		t.Errorf("an offset past the tail should get 410, got %d", code)
	}
}

func TestCatchUp_SkipsInvalidJSON(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `{broken`, `3`)

	if body := get(t, log, "/s", Options{}).Body.String(); body != `[1,3]` {
		t.Errorf("body %s", body)
	}
}

func TestServe_RefusesBadRequests(t *testing.T) {

	log := newMemoryLog(0)

	if code := get(t, log, "/s?offset=abc", Options{}).Code; code != http.StatusBadRequest {
		t.Errorf("bad offset: %d", code)
	}

	if code := get(t, log, "/s?live=websocket", Options{}).Code; code != http.StatusBadRequest {
		t.Errorf("bad live: %d", code)
	}

	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete} {

		recorder := httptest.NewRecorder()

		if err := Serve(recorder, httptest.NewRequest(method, "/s", strings.NewReader("x")), log, log, Options{}); err != nil {
			t.Fatal(err)
		}

		if recorder.Code != http.StatusMethodNotAllowed || recorder.Header().Get("Allow") != "GET, HEAD" {
			t.Errorf("%s: %d %q", method, recorder.Code, recorder.Header().Get("Allow"))
		}
	}
}

func TestHead_ReportsTheTail(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`, `3`)

	recorder := httptest.NewRecorder()

	if err := Serve(recorder, httptest.NewRequest(http.MethodHead, "/s", nil), log, log, Options{}); err != nil {
		t.Fatal(err)
	}

	if recorder.Code != http.StatusOK || recorder.Header().Get("Stream-Next-Offset") != FormatOffset(3) || recorder.Body.Len() != 0 {
		t.Errorf("status %d next %q body %q", recorder.Code, recorder.Header().Get("Stream-Next-Offset"), recorder.Body.String())
	}
}

/******************************************
 * Long-poll
 ******************************************/

func TestLongPoll_AnswersAtOnceWhenDataIsWaiting(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`)

	started := time.Now()
	response := get(t, log, "/s?offset=-1&live=long-poll", Options{LongPollTimeout: 5 * time.Second})

	if response.Code != http.StatusOK || response.Body.String() != `[1]` || time.Since(started) > time.Second {
		t.Errorf("status %d body %s after %v", response.Code, response.Body.String(), time.Since(started))
	}

	if response.Header().Get("Stream-Cursor") == "" {
		t.Error("live responses must carry Stream-Cursor")
	}
}

func TestLongPoll_TimesOutWith204(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`)

	response := get(t, log, "/s?offset="+FormatOffset(1)+"&live=long-poll", Options{LongPollTimeout: 50 * time.Millisecond})

	if response.Code != http.StatusNoContent {
		t.Fatalf("status %d", response.Code)
	}

	header := response.Header()

	if header.Get("Stream-Next-Offset") != FormatOffset(1) || header.Get("Stream-Up-To-Date") != "true" || header.Get("Stream-Cursor") == "" {
		t.Errorf("headers %v", header)
	}
}

func TestLongPoll_WakesOnAppend(t *testing.T) {

	log := newMemoryLog(0)

	go func() {
		time.Sleep(50 * time.Millisecond)
		log.append(`"late"`)
	}()

	started := time.Now()

	// PollInterval is long, so only the Waker can deliver this in time
	response := get(t, log, "/s?offset=now&live=long-poll", Options{LongPollTimeout: 5 * time.Second, PollInterval: time.Hour})

	if response.Code != http.StatusOK || response.Body.String() != `["late"]` {
		t.Errorf("status %d body %s", response.Code, response.Body.String())
	}

	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Errorf("the append should have woken the poll, took %v", elapsed)
	}
}

func TestLongPoll_PollsWithoutAWaker(t *testing.T) {

	log := newMemoryLog(0)

	go func() {
		time.Sleep(30 * time.Millisecond)
		log.append(`1`)
	}()

	request := httptest.NewRequest(http.MethodGet, "/s?offset=-1&live=long-poll", nil)
	recorder := httptest.NewRecorder()

	if err := Serve(recorder, request, log, nil, Options{LongPollTimeout: 5 * time.Second, PollInterval: 20 * time.Millisecond}); err != nil {
		t.Fatal(err)
	}

	if recorder.Code != http.StatusOK || recorder.Body.String() != `[1]` {
		t.Errorf("status %d body %s", recorder.Code, recorder.Body.String())
	}
}

// TestLongPoll_GoneWhenRetentionOvertakesTheWait pins the 410 a waiting reader gets when more entries
// arrive than the log keeps: answering 200 would skip the dropped ones without a word
func TestLongPoll_GoneWhenRetentionOvertakesTheWait(t *testing.T) {

	log := newMemoryLog(3)
	log.append(`1`)

	go func() {
		time.Sleep(50 * time.Millisecond)
		log.append(`2`, `3`, `4`, `5`, `6`) // keeps 4..6, so entry 2 is gone for a reader at 1
	}()

	response := get(t, log, "/s?offset="+FormatOffset(1)+"&live=long-poll", Options{LongPollTimeout: 5 * time.Second, PollInterval: time.Hour})

	if response.Code != http.StatusGone {
		t.Errorf("expected 410, got %d with body %s", response.Code, response.Body.String())
	}
}

// TestLongPoll_GoneWhenTheLogIsResetDuringTheWait pins the 410 for a log that starts over behind a
// waiting reader (an account deleted and recreated)
func TestLongPoll_GoneWhenTheLogIsResetDuringTheWait(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`)

	go func() {
		time.Sleep(50 * time.Millisecond)
		log.mutex.Lock()
		log.messages, log.tail = nil, 0
		log.mutex.Unlock()
		log.append(`"new"`) // the new log's tail is 1, behind the reader at 2
	}()

	response := get(t, log, "/s?offset="+FormatOffset(2)+"&live=long-poll", Options{LongPollTimeout: 5 * time.Second, PollInterval: time.Hour})

	if response.Code != http.StatusGone {
		t.Errorf("expected 410, got %d with body %s", response.Code, response.Body.String())
	}
}

/******************************************
 * SSE
 ******************************************/

// sseEvent is one parsed server-sent event
type sseEvent struct {
	name string
	data string
}

// readEvents reads events from an SSE body until the server closes it or `count` arrive
func readEvents(t *testing.T, body io.Reader, count int) []sseEvent {

	t.Helper()

	var result []sseEvent
	var current sseEvent

	scanner := bufio.NewScanner(body)

	for scanner.Scan() {

		line := scanner.Text()

		switch {

		case strings.HasPrefix(line, "event: "):
			current.name = strings.TrimPrefix(line, "event: ")

		case strings.HasPrefix(line, "data: "):
			current.data += strings.TrimPrefix(line, "data: ")

		case line == "" && current.name != "":
			result = append(result, current)
			current = sseEvent{}

			if len(result) == count {
				return result
			}
		}
	}

	return result
}

// control decodes a control event
func control(t *testing.T, event sseEvent) map[string]any {

	t.Helper()

	if event.name != "control" {
		t.Fatalf("expected a control event, got %+v", event)
	}

	result := map[string]any{}

	if err := json.Unmarshal([]byte(event.data), &result); err != nil {
		t.Fatalf("control data %q: %v", event.data, err)
	}

	return result
}

func TestSSE_StreamsHistoryThenLiveData(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`{"n":1}`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = Serve(w, r, log, log, Options{SSELifetime: 5 * time.Second, PollInterval: time.Hour})
	}))
	defer server.Close()

	response, err := http.Get(server.URL + "/s?offset=-1&live=sse")

	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	if response.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("Content-Type %q", response.Header.Get("Content-Type"))
	}

	events := make(chan []sseEvent, 1)
	go func() { events <- readEvents(t, response.Body, 4) }()

	time.Sleep(100 * time.Millisecond)
	log.append(`{"n":2}`)

	var got []sseEvent

	select {
	case got = <-events:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for events")
	}

	if len(got) != 4 {
		t.Fatalf("events %+v", got)
	}

	if got[0].name != "data" || got[0].data != `[{"n":1}]` {
		t.Errorf("first data %+v", got[0])
	}

	first := control(t, got[1])

	if first["streamNextOffset"] != FormatOffset(1) || first["upToDate"] != true || first["streamCursor"] == "" {
		t.Errorf("first control %v", first)
	}

	if got[2].name != "data" || got[2].data != `[{"n":2}]` {
		t.Errorf("second data %+v", got[2])
	}

	if second := control(t, got[3]); second["streamNextOffset"] != FormatOffset(2) {
		t.Errorf("second control %v", second)
	}
}

func TestSSE_CatchesUpInBatchesWithoutWaiting(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`, `3`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = Serve(w, r, log, log, Options{SSELifetime: 2 * time.Second, PollInterval: time.Hour, BatchLimit: 2})
	}))
	defer server.Close()

	response, err := http.Get(server.URL + "/s?live=sse")

	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	got := readEvents(t, response.Body, 4)

	if len(got) != 4 || got[0].data != `[1,2]` || got[2].data != `[3]` {
		t.Fatalf("events %+v", got)
	}

	if behind := control(t, got[1]); behind["upToDate"] != nil {
		t.Errorf("a reader still behind must not be told it is up to date: %v", behind)
	}

	if caughtUp := control(t, got[3]); caughtUp["upToDate"] != true {
		t.Errorf("the last batch must say upToDate: %v", caughtUp)
	}
}

func TestSSE_NowStartsAtTheTailAndClosesAfterItsLifetime(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = Serve(w, r, log, log, Options{SSELifetime: 100 * time.Millisecond})
	}))
	defer server.Close()

	response, err := http.Get(server.URL + "/s?offset=now&live=sse")

	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	// No count: read until the server ends the connection
	got := readEvents(t, response.Body, 0)

	if len(got) != 1 {
		t.Fatalf("expected one control event and a close, got %+v", got)
	}

	if first := control(t, got[0]); first["streamNextOffset"] != FormatOffset(2) || first["upToDate"] != true {
		t.Errorf("control %v", first)
	}
}

func TestSSE_GoneIsAnHTTPError(t *testing.T) {

	log := newMemoryLog(1)
	log.append(`1`, `2`, `3`)

	if code := get(t, log, "/s?offset=-1&live=sse", Options{}).Code; code != http.StatusGone {
		t.Errorf("status %d", code)
	}
}

/******************************************
 * Cursors
 ******************************************/

func TestResponseCursor_IsTheIntervalAndAlwaysAdvancesPastTheEcho(t *testing.T) {

	now := cursorEpoch.Add(10*cursorInterval + time.Second)
	options := Options{Now: func() time.Time { return now }}

	if got := responseCursor(options, ""); got != "10" {
		t.Errorf("cursor %s", got)
	}

	if got := responseCursor(options, "10"); got != "11" {
		t.Errorf("an echoed current cursor must advance, got %s", got)
	}

	if got := responseCursor(options, "3"); got != "10" {
		t.Errorf("an old echo is ignored, got %s", got)
	}

	if got := responseCursor(options, strconv.Itoa(-4)); got != "10" {
		t.Errorf("a malformed echo is ignored, got %s", got)
	}
}

// TestSSE_EndsAtOnceWhenTheLogIsResetBehindIt pins that a live reader whose log starts over behind it is
// let go at once, so its reconnect hears the 410, instead of waiting out the connection's lifetime
func TestSSE_EndsAtOnceWhenTheLogIsResetBehindIt(t *testing.T) {

	log := newMemoryLog(0)
	log.append(`1`, `2`)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = Serve(w, r, log, log, Options{SSELifetime: 10 * time.Second, PollInterval: time.Hour})
	}))
	defer server.Close()

	response, err := http.Get(server.URL + "/s?offset=" + FormatOffset(2) + "&live=sse")

	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = response.Body.Close() }()

	go func() {
		time.Sleep(50 * time.Millisecond)
		log.mutex.Lock()
		log.messages, log.tail = nil, 0
		log.mutex.Unlock()
		log.append(`"new"`) // wakes the reader; the new log's tail is behind it
	}()

	started := time.Now()

	if _, err := io.ReadAll(response.Body); err != nil {
		t.Fatal(err)
	}

	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Errorf("the stream should end once the log is reset behind it, took %v", elapsed)
	}
}
