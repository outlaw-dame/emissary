package service

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
)

// These fuzz targets feed the reader's parsers documents a hostile server might send.  `go test` runs the seeds
// below (and anything under testdata/fuzz) as plain tests, so they run in CI; `go test -fuzz` explores from them.

const fuzzOrigin = "https://remote.example/users/a"

// FuzzReadOutbox gives readOutbox an outbox of any shape, and serves that same document for every address it
// is asked to load.  Whatever the shape, the read must finish, and the number of loads must stay within what
// the settings allow, so a hostile outbox cannot make the server fetch without bound.
func FuzzReadOutbox(f *testing.F) {

	seeds := []string{
		`{"id":"https://remote.example/users/a/outbox","type":"OrderedCollection","first":"https://remote.example/users/a/outbox?page=1"}`,
		`{"id":"https://remote.example/users/a/outbox","type":"OrderedCollection","orderedItems":["https://remote.example/users/a/outbox","https://remote.example/users/a/outbox"],"next":"https://remote.example/users/a/outbox"}`,
		`{"id":"https://remote.example/users/a/outbox","type":"OrderedCollectionPage","orderedItems":[{"id":"https://remote.example/users/a/p/1","type":"Create","object":"https://remote.example/users/a/p/1"}],"next":"https://remote.example/users/a/outbox?page=2"}`,
		`{"id":"https://remote.example/users/a/outbox","orderedItems":[[[[[[[[["https://remote.example/x"]]]]]]]]],"next":["a","b"],"first":{"first":{"first":{}}}}`,
		`{"id":"https://other.example/outbox","type":"OrderedCollection","orderedItems":["https://other.example/p"],"next":"https://other.example/2"}`,
		`{"orderedItems":null,"items":7,"next":false,"first":3.5}`,
		`"https://remote.example/users/a/outbox"`,
		`[]`,
		`null`,
	}

	for _, seed := range seeds {
		f.Add(seed)
	}

	settings := model.SavedCollectionReaderSettings{Enabled: true, MaxPages: 3, MaxItems: 20, MaxSaved: 10}
	now := time.Unix(1_700_000_000, 0)

	// One page costs one load, and each item can cost two (the activity, then its object).
	// The actor's outbox link and the header's first page add two more.
	loadLimit := settings.MaxPages + (settings.MaxItems * 2) + 2

	f.Fuzz(func(t *testing.T, input string) {

		var value any

		if err := json.Unmarshal([]byte(input), &value); err != nil {
			t.Skip()
		}

		loads := 0

		reader := &CollectionReader{
			loadDocument: func(string) (streams.Document, error) {
				loads++

				if loads > loadLimit {
					t.Fatalf("the read made %d loads, and the settings allow %d", loads, loadLimit)
				}

				return streams.NewDocument(value), nil
			},
		}

		actor := streams.NewDocument(map[string]any{"id": fuzzOrigin, "type": "Person", "outbox": value})

		read, err := reader.readOutbox(actor, fuzzOrigin, model.CollectionMember{}, settings, now)

		if err != nil && derp.ErrorCode(err) == 0 {
			t.Fatalf("an error with no code: %v", err)
		}

		if read.seen > settings.MaxItems {
			t.Fatalf("read %d items, and the settings allow %d", read.seen, settings.MaxItems)
		}
	})
}

// FuzzCollectionPostAllowed gives the post filter a document of any shape.  It must answer, never panic.
func FuzzCollectionPostAllowed(f *testing.F) {

	f.Add(`{"id":"https://remote.example/users/a/p/1","type":"Note","attributedTo":"https://remote.example/users/a","visibility":"public","published":"2023-11-14T00:00:00Z"}`)
	f.Add(`{"id":"https://remote.example/users/a/p/1","type":"Note","attributedTo":{"id":"https://remote.example/users/a"},"inReplyTo":["x"],"published":[1,2]}`)
	f.Add(`{"type":["Note","Article"],"attributedTo":[[[]]],"to":{"a":{"b":{"c":null}}}}`)
	f.Add(`"just a string"`)

	now := time.Unix(1_700_000_000, 0)

	f.Fuzz(func(t *testing.T, input string) {

		var value any

		if err := json.Unmarshal([]byte(input), &value); err != nil {
			t.Skip()
		}

		CollectionPostAllowed(streams.NewDocument(value), fuzzOrigin, now, collectionReaderMaxAge)
	})
}

// FuzzMoveAliases gives the Move checks an actor document of any shape.  alsoKnownAs and movedTo come from a
// remote server, so a huge, nested or wrongly typed value must be read without a panic, and an actor that does
// not list the mover must never pass.
func FuzzMoveAliases(f *testing.F) {

	const mover = "https://old.example/users/a"

	f.Add(`{"id":"https://new.example/users/a","type":"Person","alsoKnownAs":["https://old.example/users/a"],"movedTo":"https://next.example/users/a"}`)
	f.Add(`{"alsoKnownAs":"https://old.example/users/a"}`)
	f.Add(`{"alsoKnownAs":[{"id":"https://old.example/users/a"},{"id":7},null,[["https://old.example/users/a"]]],"movedTo":{"id":"https://x.example"}}`)
	f.Add(`{"alsoKnownAs":[],"movedTo":[]}`)
	f.Add(`{"alsoKnownAs":{"alsoKnownAs":{"alsoKnownAs":{}}},"movedTo":false}`)
	f.Add(`{"alsoKnownAs":["  https://old.example/users/a  "],"movedTo":"   "}`)
	f.Add(`[]`)

	f.Fuzz(func(t *testing.T, input string) {

		var value any

		if err := json.Unmarshal([]byte(input), &value); err != nil {
			t.Skip()
		}

		actor := streams.NewDocument(value)

		claims := TargetClaimsActor(actor, mover)
		movedTo := movedToOf(actor)

		// A value is only ever claimed when the document really holds it
		if claims && !jsonContains(value, mover) {
			t.Fatalf("claimed %q without holding it", mover)
		}

		if movedTo != "" && movedTo != strings.TrimSpace(movedTo) {
			t.Fatalf("movedTo %q was not trimmed", movedTo)
		}
	})
}

// jsonContains returns TRUE when the string appears anywhere in the decoded JSON value
func jsonContains(value any, wanted string) bool {

	switch typed := value.(type) {

	case string:
		return typed == wanted

	case []any:
		for _, item := range typed {
			if jsonContains(item, wanted) {
				return true
			}
		}

	case map[string]any:
		for _, item := range typed {
			if jsonContains(item, wanted) {
				return true
			}
		}
	}

	return false
}
