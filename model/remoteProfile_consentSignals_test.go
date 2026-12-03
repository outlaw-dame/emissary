package model

import (
	"testing"

	"github.com/EmissarySocial/emissary/tools/asnormalizer"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestRemoteProfile_ConsentSignals reads FEP-268d's searchableBy and FEP-5e53's xRobotsTag and SPC from an
// actor, and refuses a recommendation for each signal that says no
func TestRemoteProfile_ConsentSignals(t *testing.T) {

	read := func(change func(mapof.Any)) RemoteProfile {
		actor := eligibleActor()
		change(actor)
		profile := NewRemoteProfile()
		profile.ApplyActor(streams.NewDocument(actor))
		return profile
	}

	// Nothing published: nothing refused, searchable unknown
	profile := read(func(mapof.Any) {})
	require.Nil(t, profile.Searchable)
	require.Nil(t, profile.Robots)
	require.True(t, profile.HasConsent())

	// searchableBy naming the public, in each spelling, is TRUE
	for _, public := range []any{
		"https://www.w3.org/ns/activitystreams#Public",
		[]any{"as:Public"},
		[]any{"https://remote.example/users/writer", "Public"},
	} {
		profile = read(func(a mapof.Any) { a[PropertySearchableBy] = public })
		require.NotNil(t, profile.Searchable)
		require.True(t, *profile.Searchable)
		require.True(t, profile.HasConsent())
	}

	// An empty list is no value at all (JSON-LD), so it refuses nothing
	profile = read(func(a mapof.Any) { a[PropertySearchableBy] = []any{} })
	require.Nil(t, profile.Searchable)
	require.True(t, profile.HasConsent())

	refusals := map[string]func(mapof.Any){
		"searchable by itself only": func(a mapof.Any) { a[PropertySearchableBy] = []any{"https://remote.example/users/writer"} },
		"searchable by followers":   func(a mapof.Any) { a[PropertySearchableBy] = "https://remote.example/users/writer/followers" },
		"noai":                      func(a mapof.Any) { a[PropertyXRobotsTag] = "noai, noimageai" },
		"noindex":                   func(a mapof.Any) { a[PropertyXRobotsTag] = "noindex" },
		"none":                      func(a mapof.Any) { a[PropertyXRobotsTag] = "None" },
	}

	for name, change := range refusals {
		require.False(t, read(change).HasConsent(), name)
	}

	// The stored flags the database filters on
	profile = read(refusals["searchable by itself only"])
	require.NotNil(t, profile.Searchable)
	require.False(t, *profile.Searchable)

	profile = read(refusals["noai"])
	require.Equal(t, []string{"noai", "noimageai"}, profile.Robots)
	require.True(t, profile.IsRobotsRefused)

	// Neither image training alone, nor SPC alone, refuses a recommendation
	profile = read(func(a mapof.Any) { a[PropertyXRobotsTag] = "noimageai" })
	require.False(t, profile.IsRobotsRefused)
	require.True(t, profile.HasConsent())

	profile = read(func(a mapof.Any) { a[PropertySPC] = 1 })
	require.True(t, profile.HasPrivacyControl)
	require.True(t, profile.HasConsent(), "SPC is about selling and sharing, which a recommendation does not do")
}

// TestUser_SearchableBy_RoundTrips reads Emissary's own actor back as a RemoteProfile, both ways
func TestUser_SearchableBy_RoundTrips(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	// As RefreshRemoteProfile reads an actor: across the wire, then through the normalizer
	read := func() RemoteProfile {
		normalized := asnormalizer.Actor(streams.NewDocument(asJSONMap(t, user.GetJSONLD())))
		profile := NewRemoteProfile()
		profile.ApplyActor(streams.NewDocument(normalized))
		return profile
	}

	profile := read()
	require.False(t, *profile.Searchable)
	require.True(t, profile.IsRobotsRefused)
	require.False(t, profile.HasConsent())

	user.PrivacyOptOut = true
	require.True(t, read().HasPrivacyControl)

	user.IsIndexable = true
	user.IsDiscoverable = true
	user.AllowAITraining = true
	profile = read()
	require.True(t, *profile.Searchable)
	require.False(t, profile.IsRobotsRefused)
	require.True(t, profile.HasConsent())
}
