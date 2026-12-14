package service

import (
	"context"
	"errors"
	"time"

	"bytes"
	"compress/gzip"
	"github.com/benpate/data"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests hold the bottom of the real client stack (ActivityStream.activityPubClient) to the limits a
// hostile server meets in production.  The saved Collection reader loads every outbox, page and post
// through it, so a remote server picks what comes back and how much of it.

// paddedNote returns a Note with this id whose JSON is exactly size bytes
func paddedNote(id string, size int) []byte {

	head := `{"id":"` + id + `","type":"Note","content":"`
	const tail = `"}`

	return []byte(head + strings.Repeat("a", size-len(head)-len(tail)) + tail)
}

// limitsStack returns the real bottom layer, for a server at the given hostname
func limitsStack(hostname string) streams.Client {
	service := &ActivityStream{hostname: hostname, version: "test"}

	// The key lookup fails (there is no database) and the request goes out unsigned, which is all these tests need
	service.newSession = func(time.Duration) (data.Session, context.CancelFunc, error) {
		return nil, func() {}, errors.New("no database in this test")
	}

	return service.activityPubClient("Application", primitive.NilObjectID)
}

func TestActivityStream_ClientRefusesADocumentOverTheCap(t *testing.T) {

	// The Note names the address it is served from, as a real document does
	serve := func(size int) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/activity+json")
			_, _ = w.Write(paddedNote("http://"+r.Host+"/doc", size))
		}))
		t.Cleanup(server.Close)
		return server.URL + "/doc"
	}

	t.Run("at the cap", func(t *testing.T) {
		document, err := limitsStack("localhost").Load(serve(streams.MaxResponseSize))
		require.NoError(t, err)
		require.Equal(t, "Note", document.Type())
	})

	t.Run("one byte over", func(t *testing.T) {
		_, err := limitsStack("localhost").Load(serve(streams.MaxResponseSize + 1))
		require.Error(t, err)
	})

	t.Run("far over", func(t *testing.T) {
		_, err := limitsStack("localhost").Load(serve(8 * streams.MaxResponseSize))
		require.Error(t, err)
	})
}

// TestActivityStream_ClientRefusesACompressionBomb checks that the cap counts bytes after decompression, so a
// few kilobytes on the wire cannot become a gigabyte in memory
func TestActivityStream_ClientRefusesACompressionBomb(t *testing.T) {

	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	_, err := writer.Write(paddedNote("http://bomb.invalid/doc", 16*streams.MaxResponseSize))
	require.NoError(t, err)
	require.NoError(t, writer.Close())
	require.Less(t, compressed.Len(), streams.MaxResponseSize, "the bomb must be small on the wire for the test to mean anything")

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/activity+json")
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(compressed.Bytes())
	}))
	defer server.Close()

	_, err = limitsStack("localhost").Load(server.URL + "/doc")
	require.Error(t, err)
}

// TestActivityStream_ClientDoesNotReachPrivateAddresses checks that an instance on a public hostname never
// connects to a loopback or private address, which is how a hostile outbox would aim this server inward
func TestActivityStream_ClientDoesNotReachPrivateAddresses(t *testing.T) {

	var hits atomic.Int32

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/activity+json")
		_, _ = w.Write([]byte(`{"id":"urn:inside","type":"Note"}`))
	}))
	defer server.Close()

	_, err := limitsStack("social.example").Load(server.URL)

	require.Error(t, err)
	require.Zero(t, hits.Load(), "the private address was reached")

	// A redirect from the same server to itself is no different
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, server.URL, http.StatusFound)
	}))
	defer redirect.Close()

	_, err = limitsStack("social.example").Load(redirect.URL)

	require.Error(t, err)
	require.Zero(t, hits.Load(), "a redirect reached the private address")
}
