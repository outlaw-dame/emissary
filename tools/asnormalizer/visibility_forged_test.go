package asnormalizer

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/stretchr/testify/require"
)

// TestNormalizedVisibility_OnlyTheFourWords pins what the bare-URL fallback will read back.  Anything else a
// document carries under "visibility" is ignored.
func TestNormalizedVisibility_OnlyTheFourWords(t *testing.T) {

	read := func(value any) string {
		return normalizedVisibility(streams.NewDocument(map[string]any{propertyVisibility: value}))
	}

	for _, word := range []string{"public", "unlisted", "private", "direct"} {
		require.Equal(t, word, read(word))
	}

	for _, value := range []any{"", "Public", " public", "public ", "followers", "all", "https://www.w3.org/ns/activitystreams#Public", 1, true, nil, map[string]any{"public": true}} {
		require.Empty(t, read(value), "%v", value)
	}

	require.Empty(t, normalizedVisibility(streams.NewDocument(map[string]any{})))
}

// TestClient_ForgedVisibilityNeverMakesAPostPublic loads documents that carry a literal "visibility" key and no
// addressing, the way a remote author could serve them.  The key is only trusted on an object this package
// normalized itself and reached by a Create's bare URL, so each shape below has to stay out of "public".
func TestClient_ForgedVisibilityNeverMakesAPostPublic(t *testing.T) {

	const author = "https://example.com/alice"

	forged := func(id string) map[string]any {
		note := testNote(id, author)
		note[propertyVisibility] = "public"
		return note
	}

	// A Create that holds the forged note inline.  Its object is not a URL, so nothing was normalized for it.
	inlineCreate := map[string]any{
		vocab.PropertyID:     "https://example.com/create/inline",
		vocab.PropertyType:   vocab.ActivityTypeCreate,
		vocab.PropertyActor:  author,
		vocab.PropertyObject: forged("https://example.com/note/inline"),
		vocab.PropertyTo:     []any{vocab.NamespaceActivityStreamsPublic},
	}

	// A Note that is not an activity but has an "object" property that is a string
	objectNote := forged("https://example.com/note/with-object")
	objectNote[vocab.PropertyObject] = "https://example.com/somewhere"

	// A Create whose object URL answers with a note that carries a word that is not one of the four
	oddWord := testNote("https://example.com/note/odd", author)
	oddWord[propertyVisibility] = "Public"

	_, root, _ := newTestStack(map[string]map[string]any{
		"https://example.com/create/inline":    inlineCreate,
		"https://example.com/note/forged":      forged("https://example.com/note/forged"),
		"https://example.com/note/with-object": objectNote,
		"https://example.com/create/odd": {
			vocab.PropertyID:     "https://example.com/create/odd",
			vocab.PropertyType:   vocab.ActivityTypeCreate,
			vocab.PropertyActor:  author,
			vocab.PropertyObject: "https://example.com/note/odd",
			vocab.PropertyTo:     []any{vocab.NamespaceActivityStreamsPublic},
		},
		"https://example.com/note/odd": oddWord,
		author:                         testActor(author),
	})

	for _, url := range []string{
		"https://example.com/create/inline",
		"https://example.com/note/forged",
		"https://example.com/note/with-object",
		"https://example.com/create/odd",
	} {
		result, err := root.Load(url)
		require.NoError(t, err, url)
		require.Nil(t, result.Value().(map[string]any)[propertyVisibility], url)
	}
}
