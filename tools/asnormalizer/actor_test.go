package asnormalizer

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestActor_KeepsConsentFlagsAndTheirAbsence keeps discoverable and indexable whenever they are published,
// FALSE included, and leaves them out when they are not.  Until 2026-12-01 indexable was dropped and
// discoverable kept only when TRUE, so a RemoteProfile could never see an account say no.
func TestActor_KeepsConsentFlagsAndTheirAbsence(t *testing.T) {

	refusing := Actor(streams.NewDocument(map[string]any{
		"type":         "Person",
		"id":           "https://example.com/users/ben",
		"discoverable": false,
		"indexable":    false,
		"suspended":    false,
		"memorial":     false,
	}))

	require.Equal(t, false, refusing["discoverable"])
	require.Equal(t, false, refusing["indexable"])
	require.Equal(t, false, refusing["suspended"])
	require.Equal(t, false, refusing["memorial"])

	consenting := Actor(streams.NewDocument(map[string]any{
		"type":         "Person",
		"id":           "https://example.com/users/amy",
		"discoverable": true,
		"indexable":    true,
		"suspended":    true,
		"memorial":     true,
	}))

	require.Equal(t, true, consenting["discoverable"])
	require.Equal(t, true, consenting["indexable"])
	require.Equal(t, true, consenting["suspended"])
	require.Equal(t, true, consenting["memorial"])

	silent := Actor(streams.NewDocument(map[string]any{
		"type": "Person",
		"id":   "https://pixel.example/users/cat",
	}))

	for _, property := range []string{"discoverable", "indexable", "suspended", "memorial", "featuredTags", "accountType", "summaryMap", "nameMap"} {
		require.NotContains(t, silent, property, "an absent "+property+" stays absent")
	}
}

// TestActor_KeepsFeaturedTags keeps the featuredTags collection, as a URL or embedded
func TestActor_KeepsFeaturedTags(t *testing.T) {

	linked := Actor(streams.NewDocument(map[string]any{
		"type":         "Person",
		"id":           "https://example.com/users/ben",
		"featuredTags": "https://example.com/users/ben/collections/tags",
	}))

	require.Equal(t, "https://example.com/users/ben/collections/tags", linked["featuredTags"])

	embedded := Actor(streams.NewDocument(map[string]any{
		"type": "Person",
		"id":   "https://example.com/users/ben",
		"featuredTags": map[string]any{
			"type":  "Collection",
			"items": []any{map[string]any{"type": "Hashtag", "name": "#books"}},
		},
	}))

	collection, isMap := embedded["featuredTags"].(map[string]any)
	require.True(t, isMap)
	require.Equal(t, "Collection", collection["type"])
}

// TestActor_KeepsAccountTypeAndLanguageMaps keeps a plain accountType string and the bio's and name's
// language maps, and drops a value of the wrong shape
func TestActor_KeepsAccountTypeAndLanguageMaps(t *testing.T) {

	result := Actor(streams.NewDocument(map[string]any{
		"type":        "Person",
		"id":          "https://example.com/users/ben",
		"accountType": "WRITER",
		"summaryMap":  map[string]any{"en": "Poems. #NoAI", "de": "Gedichte.", "xx": 42},
		"nameMap":     map[string]any{"en": "Ben"},
	}))

	require.Equal(t, "WRITER", result["accountType"])
	require.Equal(t, map[string]string{"en": "Poems. #NoAI", "de": "Gedichte."}, result["summaryMap"])
	require.Equal(t, map[string]string{"en": "Ben"}, result["nameMap"])

	wrongShape := Actor(streams.NewDocument(map[string]any{
		"type":        "Person",
		"id":          "https://example.com/users/ben",
		"accountType": map[string]any{"name": "WRITER"},
		"summaryMap":  "not a map",
	}))

	require.NotContains(t, wrongShape, "accountType")
	require.NotContains(t, wrongShape, "summaryMap")
}

// TestActor_KeepsCanFeaturePolicy keeps who may feature an account in a Collection, as lists of IDs, and
// nothing else from its interaction policy
func TestActor_KeepsCanFeaturePolicy(t *testing.T) {

	actor := streams.NewDocument(mapof.Any{
		vocab.PropertyID:   "https://remote.example/users/writer",
		vocab.PropertyType: vocab.ActorTypePerson,
		"interactionPolicy": mapof.Any{
			"canFeature": mapof.Any{
				"automaticApproval": "https://www.w3.org/ns/activitystreams#Public",
				"manualApproval":    []any{mapof.Any{"id": "https://remote.example/users/writer/followers"}, 7},
			},
			"canQuote": mapof.Any{"automaticApproval": "https://www.w3.org/ns/activitystreams#Public"},
		},
	})

	result := Actor(actor)

	require.Equal(t, map[string]any{"canFeature": map[string]any{
		"automaticApproval": []string{"https://www.w3.org/ns/activitystreams#Public"},
		"manualApproval":    []string{"https://remote.example/users/writer/followers"},
	}}, result["interactionPolicy"])

	// Absent stays absent
	delete(actor.Map(), "interactionPolicy")
	require.NotContains(t, Actor(actor), "interactionPolicy")
}

// TestActor_KeepsAlsoKnownAs keeps the accounts an actor lists as its other accounts, whether the value is one
// address, a list, or objects with an id, because a Move is honored only when the new account lists the old one.
// Entries that are not addresses, repeats, and everything past the limit are dropped; an actor that lists none
// has no key.  Until this was added the normalizer dropped the property, so no Move could be confirmed.
func TestActor_KeepsAlsoKnownAs(t *testing.T) {

	actor := func(value any) map[string]any {
		return Actor(streams.NewDocument(map[string]any{"type": "Person", "id": "https://new.example/users/a", "alsoKnownAs": value}))
	}

	require.Equal(t, []string{"https://old.example/users/a"}, actor("https://old.example/users/a")["alsoKnownAs"])
	require.Equal(t, []string{"https://old.example/users/a", "https://older.example/users/a"}, actor([]any{"https://old.example/users/a", "https://older.example/users/a"})["alsoKnownAs"])
	require.Equal(t, []string{"https://old.example/users/a"}, actor([]any{map[string]any{"id": "https://old.example/users/a"}})["alsoKnownAs"])
	require.Equal(t, []string{"https://old.example/users/a"}, actor([]any{"https://old.example/users/a", "https://old.example/users/a", 7, true, ""})["alsoKnownAs"], "repeats and values that are not addresses are dropped")

	many := make([]any, 0, 40)

	for index := range 40 {
		many = append(many, "https://old.example/users/"+string(rune('a'+index%26))+string(rune('a'+index/26)))
	}

	require.Len(t, actor(many)["alsoKnownAs"], alsoKnownAsMaxValues)

	junk := make([]any, 0, alsoKnownAsMaxValues+1)

	for range alsoKnownAsMaxValues {
		junk = append(junk, 7)
	}

	junk = append(junk, "https://old.example/users/late")
	require.Empty(t, actor(junk)["alsoKnownAs"], "entries past the limit are not examined, kept or not")

	_, present := actor([]any{})["alsoKnownAs"]
	require.False(t, present, "an empty list leaves no key")

	_, present = Actor(streams.NewDocument(map[string]any{"type": "Person", "id": "https://new.example/users/a"}))["alsoKnownAs"]
	require.False(t, present, "an actor that lists none has no key")
}
