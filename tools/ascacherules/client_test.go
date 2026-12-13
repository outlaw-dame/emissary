package ascacherules

import (
	"net/http"
	"testing"

	"github.com/EmissarySocial/emissary/tools/cacheheader"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/stretchr/testify/require"
)

// stubClient answers every Load with one canned document
type stubClient struct {
	document streams.Document
}

func (stub *stubClient) SetRootClient(streams.Client)                  {}
func (stub *stubClient) Load(string, ...any) (streams.Document, error) { return stub.document, nil }
func (stub *stubClient) Save(streams.Document) error                   { return nil }
func (stub *stubClient) Delete(string) error                           { return nil }

// loadedMaxAge runs a document through the rules, as the cache's inner client would, and returns the max-age
// the cache is then told to store it by
func loadedMaxAge(t *testing.T, document map[string]any, cacheControl string) int64 {

	t.Helper()

	loaded := streams.NewDocument(document)
	header := http.Header{}

	if cacheControl != "" {
		header.Set("Cache-Control", cacheControl)
	}

	loaded.SetHTTPHeader(header)

	result, err := New(&stubClient{document: loaded}).Load("https://example.com/x")
	require.NoError(t, err)

	return cacheheader.Parse(result.HTTPHeader()).MaxAge
}

// TestCollectionMaxAge pins the window for Collections and their pages.  An outbox that states no freshness
// must not be cached for the cache's one-week default, or a reader of the outbox never sees a new post.
func TestCollectionMaxAge(t *testing.T) {

	t.Run("silence becomes the ceiling", func(t *testing.T) {
		require.Equal(t, int64(minute), collectionMaxAge(cacheheader.Header{}))
	})

	t.Run("max-age zero is treated as silence", func(t *testing.T) {
		require.Equal(t, int64(minute), collectionMaxAge(cacheheader.Header{MaxAge: 0}))
	})

	t.Run("a shorter max-age is honored", func(t *testing.T) {
		require.Equal(t, int64(20), collectionMaxAge(cacheheader.Header{MaxAge: 20}))
	})

	t.Run("a longer max-age is cut to a minute", func(t *testing.T) {
		require.Equal(t, int64(minute), collectionMaxAge(cacheheader.Header{MaxAge: week}))
	})
}

// TestClient_LoadCollections runs real documents through Load, so a change to the switch that stops the rule
// from being applied fails here too
func TestClient_LoadCollections(t *testing.T) {

	page := map[string]any{vocab.PropertyID: "https://example.com/outbox?page=1", vocab.PropertyType: vocab.CoreTypeOrderedCollectionPage}
	collection := map[string]any{vocab.PropertyID: "https://example.com/outbox", vocab.PropertyType: vocab.CoreTypeOrderedCollection}

	t.Run("a page with no Cache-Control is cached for a minute", func(t *testing.T) {
		require.Equal(t, int64(minute), loadedMaxAge(t, page, ""))
	})

	t.Run("a collection with no Cache-Control is cached for a minute", func(t *testing.T) {
		require.Equal(t, int64(minute), loadedMaxAge(t, collection, ""))
	})

	t.Run("a collection that asks for a week is cut to a minute", func(t *testing.T) {
		require.Equal(t, int64(minute), loadedMaxAge(t, collection, "max-age=604800"))
	})

	t.Run("a note keeps the day it always had", func(t *testing.T) {
		note := map[string]any{vocab.PropertyID: "https://example.com/n/1", vocab.PropertyType: vocab.ObjectTypeNote}
		require.Equal(t, int64(day), loadedMaxAge(t, note, ""))
	})
}

// TestActorMaxAge pins the cache window for ActivityPub Actor documents.  This is a security
// parameter, not a performance knob: the window in which a stale Actor is served is also the window
// in which a REVOKED key keeps being accepted (BUG-22 D2).
func TestActorMaxAge(t *testing.T) {

	// An origin that says nothing gets our default.  Silence and `max-age=0` parse identically, so
	// this branch also covers the (many) peers that send no Cache-Control at all.
	t.Run("silence uses the default", func(t *testing.T) {
		require.Equal(t, int64(12*hour), actorMaxAge(cacheheader.Header{}))
	})

	// An origin asking to stay fresh is HONORED. The old rule promoted Mastodon's 3-minute max-age
	// to a full day, overriding a peer that was actively asking to be re-fetched.
	t.Run("short max-age is honored", func(t *testing.T) {
		require.Equal(t, int64(180), actorMaxAge(cacheheader.Header{MaxAge: 180}))
	})

	// A shared cache prefers s-maxage when the origin states both.
	t.Run("s-maxage wins over max-age", func(t *testing.T) {
		require.Equal(t, int64(300), actorMaxAge(cacheheader.Header{SMaxAge: 300, MaxAge: 900}))
	})

	// The ceiling is the change that matters most: a month down to a day.
	t.Run("ceiling is one day", func(t *testing.T) {
		require.Equal(t, int64(day), actorMaxAge(cacheheader.Header{MaxAge: month}))
	})

	// A floor keeps a peer from making its Actor effectively uncacheable one request at a time.
	t.Run("floor is one minute", func(t *testing.T) {
		require.Equal(t, int64(minute), actorMaxAge(cacheheader.Header{MaxAge: 5}))
	})

	// The default must sit under the ceiling, or the ceiling would never bind.
	t.Run("default is below the ceiling", func(t *testing.T) {
		require.Less(t, actorMaxAge(cacheheader.Header{}), int64(day))
	})
}
