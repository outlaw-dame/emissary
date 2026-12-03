package asnormalizer

import (
	"fmt"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
)

// TestActor_KeepsConsentSignals keeps searchableBy (as ids), xRobotsTag (as a string), and SPC (as TRUE)
func TestActor_KeepsConsentSignals(t *testing.T) {

	result := Actor(streams.NewDocument(map[string]any{
		"type":         "Person",
		"id":           "https://example.com/users/ben",
		"searchableBy": []any{"https://www.w3.org/ns/activitystreams#Public", map[string]any{"id": "https://example.com/users/ben/followers"}},
		"xRobotsTag":   "noai, noimageai",
		"SPC":          1,
	}))

	require.Equal(t, []string{"https://www.w3.org/ns/activitystreams#Public", "https://example.com/users/ben/followers"}, result["searchableBy"])
	require.Equal(t, "noai, noimageai", result["xRobotsTag"])
	require.Equal(t, true, result["SPC"])

	// One string is one id
	single := Actor(streams.NewDocument(map[string]any{
		"type":         "Person",
		"id":           "https://example.com/users/amy",
		"searchableBy": "https://example.com/users/amy",
	}))
	require.Equal(t, []string{"https://example.com/users/amy"}, single["searchableBy"])

	// Nothing published, an empty list, an empty string, and a falsy SPC are all absent
	absent := Actor(streams.NewDocument(map[string]any{
		"type":         "Person",
		"id":           "https://example.com/users/cal",
		"searchableBy": []any{},
		"xRobotsTag":   "",
		"SPC":          0,
		"secGPC":       false,
	}))

	require.NotContains(t, absent, "searchableBy", "[] is no value (FEP-268d), and is never kept")
	require.NotContains(t, absent, "xRobotsTag")
	require.NotContains(t, absent, "SPC")

	// secGPC is read as SPC
	alternate := Actor(streams.NewDocument(map[string]any{"type": "Person", "id": "https://example.com/users/dee", "secGPC": "1"}))
	require.Equal(t, true, alternate["SPC"])

	// A list of robots values is joined
	joined := Actor(streams.NewDocument(map[string]any{"type": "Person", "id": "https://example.com/users/eve", "xRobotsTag": []any{"noai", "noindex"}}))
	require.Equal(t, "noai, noindex", joined["xRobotsTag"])
}

// TestActor_BoundsSearchableBy keeps at most 16 distinct ids
func TestActor_BoundsSearchableBy(t *testing.T) {

	values := make([]any, 0, 40)
	for index := range 20 {
		values = append(values, fmt.Sprintf("https://example.com/users/%d", index), fmt.Sprintf("https://example.com/users/%d", index))
	}

	result := Actor(streams.NewDocument(map[string]any{"type": "Person", "id": "https://example.com/users/x", "searchableBy": values}))

	kept := result["searchableBy"].([]string)
	require.Len(t, kept, searchableByMaxValues)
	require.Equal(t, "https://example.com/users/0", kept[0])
	require.Equal(t, "https://example.com/users/1", kept[1], "repeats are dropped")
}

// TestObject_KeepsConsentSignals keeps an object's signals, and reads a Create's when its object has none
func TestObject_KeepsConsentSignals(t *testing.T) {

	note := Object(nil, streams.NewDocument(map[string]any{
		"type":         "Note",
		"id":           "https://example.com/notes/1",
		"content":      "hello",
		"searchableBy": []any{"https://example.com/users/ben"},
		"xRobotsTag":   "noai",
	}))

	require.Equal(t, []string{"https://example.com/users/ben"}, note["searchableBy"])
	require.Equal(t, "noai", note["xRobotsTag"])

	wrapped := Object(nil, streams.NewDocument(map[string]any{
		"type":  "Create",
		"id":    "https://example.com/activities/1",
		"actor": "https://example.com/users/ben",
		"SPC":   1,
		"object": map[string]any{
			"type":       "Note",
			"id":         "https://example.com/notes/2",
			"content":    "hello",
			"xRobotsTag": "noindex",
		},
	}))

	require.Equal(t, "noindex", wrapped["xRobotsTag"])
	require.Equal(t, true, wrapped["SPC"], "the Create's own signal applies to its object")

	empty := Object(nil, streams.NewDocument(map[string]any{"type": "Note", "id": "https://example.com/notes/3", "searchableBy": []any{}}))
	require.NotContains(t, empty, "searchableBy")
}

// TestConsentSignals_NamesMatchModel keeps the property names this package repeats in step with model's
func TestConsentSignals_NamesMatchModel(t *testing.T) {
	require.Equal(t, model.PropertySearchableBy, propertySearchableBy)
	require.Equal(t, model.PropertyXRobotsTag, propertyXRobotsTag)
	require.Equal(t, model.PropertySPC, propertySPC)
}
