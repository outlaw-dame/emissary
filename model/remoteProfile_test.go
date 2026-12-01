package model

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// eligibleActor returns an actor that has opted into everything, for each case to break one way
func eligibleActor() mapof.Any {
	return mapof.Any{
		vocab.PropertyID:      "https://remote.example/users/writer",
		vocab.PropertyType:    vocab.ActorTypePerson,
		vocab.PropertyName:    "A Writer",
		vocab.PropertySummary: "<p>I write about #books.</p>",
		"discoverable":        true,
		"indexable":           true,
	}
}

// TestRemoteProfile_IsRecommendable requires both consents and no refusal of any kind
func TestRemoteProfile_IsRecommendable(t *testing.T) {

	read := func(change func(mapof.Any)) RemoteProfile {
		actor := eligibleActor()
		change(actor)
		profile := NewRemoteProfile()
		profile.ApplyActor(streams.NewDocument(actor))
		return profile
	}

	require.True(t, read(func(mapof.Any) {}).IsRecommendable())

	refusals := map[string]func(mapof.Any){
		"not discoverable":    func(a mapof.Any) { a["discoverable"] = false },
		"discoverable absent": func(a mapof.Any) { delete(a, "discoverable") },
		"not indexable":       func(a mapof.Any) { a["indexable"] = false },
		"indexable absent":    func(a mapof.Any) { delete(a, "indexable") },
		"#NoAI in the bio":    func(a mapof.Any) { a[vocab.PropertySummary] = "Poems. #NoAI" },
		"#NoBot in the name":  func(a mapof.Any) { a[vocab.PropertyName] = "Writer #NoBot" },
		"#NoLLMs in a field": func(a mapof.Any) {
			a["attachment"] = []any{mapof.Any{"type": "PropertyValue", "name": "Policy", "value": "#NoLLMs"}}
		},
		"#NoCrawl in its tags": func(a mapof.Any) { a["tag"] = []any{mapof.Any{"type": "Hashtag", "name": "#NoCrawl"}} },
		"automated (Service)":  func(a mapof.Any) { a[vocab.PropertyType] = vocab.ActorTypeService },
		"suspended":            func(a mapof.Any) { a["suspended"] = true },
		"memorial":             func(a mapof.Any) { a["memorial"] = true },
		"moved":                func(a mapof.Any) { a["movedTo"] = "https://elsewhere.example/users/writer" },
	}

	for name, change := range refusals {
		require.False(t, read(change).IsRecommendable(), name)
	}

	// An organization or a locked account is still eligible; how it is ranked is the recommender's choice
	require.True(t, read(func(a mapof.Any) { a[vocab.PropertyType] = vocab.ActorTypeOrganization }).IsRecommendable())
	require.True(t, read(func(a mapof.Any) { a["manuallyApprovesFollowers"] = true }).IsRecommendable())
}

// TestRemoteProfile_AddSource keeps one entry per source, refreshed
func TestRemoteProfile_AddSource(t *testing.T) {

	profile := NewRemoteProfile()
	profile.AddSource(RemoteProfileSource{Name: "fedidb", Reason: "popular", Rank: 9, Date: 1})
	profile.AddSource(RemoteProfileSource{Name: "owncast", Reason: "streamer", Date: 1})
	profile.AddSource(RemoteProfileSource{Name: "fedidb", Reason: "popular", Rank: 3, Date: 2})

	require.Len(t, profile.Sources, 2)
	require.Equal(t, 3, profile.Sources["fedidb"].Rank)
}
