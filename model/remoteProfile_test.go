package model

import (
	"testing"
	"time"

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

// TestRemoteProfile_HasConsent requires every published consent and no refusal of any kind
func TestRemoteProfile_HasConsent(t *testing.T) {

	read := func(change func(mapof.Any)) RemoteProfile {
		actor := eligibleActor()
		change(actor)
		profile := NewRemoteProfile()
		profile.ApplyActor(streams.NewDocument(actor))
		return profile
	}

	require.True(t, read(func(mapof.Any) {}).HasConsent())

	refusals := map[string]func(mapof.Any){
		"not discoverable":       func(a mapof.Any) { a["discoverable"] = false },
		"not indexable":          func(a mapof.Any) { a["indexable"] = false },
		"neither, flags absent":  func(a mapof.Any) { delete(a, "discoverable"); a["indexable"] = false },
		"#NoAI in the bio":       func(a mapof.Any) { a[vocab.PropertySummary] = "Poems. #NoAI" },
		"NoAI as a word":         func(a mapof.Any) { a[vocab.PropertySummary] = "Poems. NoAI, thanks." },
		"#NoBot in the name":     func(a mapof.Any) { a[vocab.PropertyName] = "Writer #NoBot" },
		"#NoAI in a summaryMap":  func(a mapof.Any) { a["summaryMap"] = mapof.Any{"de": "Gedichte. #NoAI"} },
		"nobot in a nameMap":     func(a mapof.Any) { a["nameMap"] = mapof.Any{"fr": "Écrivain nobot"} },
		"NoSearch tag, bare":     func(a mapof.Any) { a["tag"] = []any{mapof.Any{"type": "Hashtag", "name": "NoSearch"}} },
		"#NoIndex with an &shy;": func(a mapof.Any) { a[vocab.PropertySummary] = "Poems. #No&shy;Index" },
		"unavailable":            func(a mapof.Any) {}, // set below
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
		profile := read(change)
		if name == "unavailable" {
			profile.IsUnavailable = true
		}
		require.False(t, profile.HasConsent(), name)
	}

	// An organization or a locked account is still eligible; how it is ranked is the recommender's choice
	require.True(t, read(func(a mapof.Any) { a[vocab.PropertyType] = vocab.ActorTypeOrganization }).HasConsent())
	require.True(t, read(func(a mapof.Any) { a["manuallyApprovesFollowers"] = true }).HasConsent())
}

// TestRemoteProfile_ConsentIsTriState holds a published flag to its value, and a software that publishes no
// such flag to its opt-out markers alone (Damon, 2026-12-01)
func TestRemoteProfile_ConsentIsTriState(t *testing.T) {

	read := func(actor mapof.Any) RemoteProfile {
		profile := NewRemoteProfile()
		profile.ApplyActor(streams.NewDocument(actor))
		return profile
	}

	// Neither flag published: judged by markers alone
	bare := mapof.Any{vocab.PropertyID: "https://pixel.example/users/a", vocab.PropertyType: vocab.ActorTypePerson}
	profile := read(bare)
	require.Nil(t, profile.Discoverable)
	require.Nil(t, profile.Indexable)
	require.True(t, profile.HasConsent())

	bare[vocab.PropertySummary] = "Photos. #NoBot"
	require.False(t, read(bare).HasConsent())

	// One published, one not: the published one must be TRUE
	onlyDiscoverable := mapof.Any{vocab.PropertyID: "https://pixel.example/users/b", "discoverable": true}
	profile = read(onlyDiscoverable)
	require.Equal(t, true, *profile.Discoverable)
	require.Nil(t, profile.Indexable)
	require.True(t, profile.HasConsent())

	onlyDiscoverable["discoverable"] = false
	profile = read(onlyDiscoverable)
	require.Equal(t, false, *profile.Discoverable)
	require.False(t, profile.HasConsent(), "an explicit FALSE always excludes")
}

// TestRemoteProfile_ApplyActor_Identity builds the handle from preferredUsername and the actor's host, and
// takes the avatar from the icon alone, never the header image
func TestRemoteProfile_ApplyActor_Identity(t *testing.T) {

	actor := eligibleActor()
	actor[vocab.PropertyPreferredUsername] = "writer"
	actor[vocab.PropertyImage] = mapof.Any{"type": "Image", "url": "https://remote.example/header.png"}
	actor["accountType"] = "WRITER"

	profile := NewRemoteProfile()
	profile.ApplyActor(streams.NewDocument(actor))

	require.Equal(t, "@writer@remote.example", profile.Handle)
	require.Empty(t, profile.IconURL, "the header image is not an avatar")
	require.Equal(t, "WRITER", profile.AccountType)

	actor[vocab.PropertyIcon] = mapof.Any{"type": "Image", "url": "https://remote.example/avatar.png"}
	delete(actor, vocab.PropertyPreferredUsername)
	profile.ApplyActor(streams.NewDocument(actor))

	require.Equal(t, "https://remote.example/avatar.png", profile.IconURL)
	require.Empty(t, profile.Handle, "no username, no handle")
}

// TestRemoteProfile_Redact keeps only an account's decisions
func TestRemoteProfile_Redact(t *testing.T) {

	profile := NewRemoteProfile()
	profile.ActorID = "https://remote.example/users/a"
	profile.Name, profile.Handle, profile.IconURL = "A", "@a@remote.example", "https://remote.example/a.png"
	profile.FeaturedTags, profile.PinnedIDs = []string{"books"}, []string{"https://remote.example/1"}
	profile.AddOptOutMarkers("noai")
	profile.AddSource(RemoteProfileSource{Name: "fedidb"})

	profile.Redact()

	require.Empty(t, profile.Name)
	require.Empty(t, profile.Handle)
	require.Empty(t, profile.IconURL)
	require.Empty(t, profile.FeaturedTags)
	require.Empty(t, profile.PinnedIDs)
	require.Equal(t, "https://remote.example/users/a", profile.ActorID)
	require.Equal(t, []string{"noai"}, profile.OptOutMarkers)
	require.True(t, profile.IsOptedOut)
	require.Len(t, profile.Sources, 1)
}

// TestRemoteProfileSourceKey escapes what MongoDB reads inside a field name, reversibly
func TestRemoteProfileSourceKey(t *testing.T) {
	require.Equal(t, "directory:mastodon%2Esocial", RemoteProfileSourceKey("directory:mastodon.social"))
	require.Equal(t, "%24where%25", RemoteProfileSourceKey("$where%"))
	require.Equal(t, "fedidb", RemoteProfileSourceKey("fedidb"))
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

// TestRemoteProfile_CanFeature reads Mastodon 4.6's Collections consent (interactionPolicy.canFeature): only an
// account that lets the public feature it without asking may be recommended, and an actor without the
// policy is judged as before
func TestRemoteProfile_CanFeature(t *testing.T) {

	read := func(policy any) RemoteProfile {
		actor := eligibleActor()
		if policy != nil {
			actor["interactionPolicy"] = mapof.Any{"canFeature": policy}
		}
		profile := NewRemoteProfile()
		profile.ApplyActor(streams.NewDocument(actor))
		return profile
	}

	// Not published: nil, and the account is judged by its other flags
	profile := read(nil)
	require.Nil(t, profile.CanFeature)
	require.True(t, profile.HasConsent())

	// The public, in each spelling Mastodon and other software use
	for _, public := range []any{vocab.NamespaceActivityStreamsPublic, vocab.NamespaceASPublic, "Public", []any{vocab.NamespaceActivityStreamsPublic}} {
		profile = read(mapof.Any{"automaticApproval": public})
		require.Equal(t, true, *profile.CanFeature, public)
		require.True(t, profile.HasConsent(), public)
	}

	refusals := map[string]any{
		"followers only (a locked account)": mapof.Any{"automaticApproval": []any{"https://remote.example/users/writer/followers"}},
		"itself only (not discoverable)":    mapof.Any{"automaticApproval": []any{"https://remote.example/users/writer"}},
		"the public may only ask":           mapof.Any{"manualApproval": []any{vocab.NamespaceActivityStreamsPublic}},
	}

	for name, policy := range refusals {
		profile = read(policy)
		require.NotNil(t, profile.CanFeature, name)
		require.False(t, *profile.CanFeature, name)
		require.False(t, profile.HasConsent(), name)
	}
}

// TestRemoteProfileActiveUntil keeps an account active for 45 days after its second newest post or its
// fourth newest boost, whichever is later (Damon, 2026-12-01)
func TestRemoteProfileActiveUntil(t *testing.T) {

	day := int64(24 * 60 * 60)
	window := 45 * day

	require.Zero(t, RemoteProfileActiveUntil(nil, nil))
	require.Zero(t, RemoteProfileActiveUntil([]int64{100 * day}, []int64{100 * day, 99 * day, 98 * day}), "one post and three boosts are not enough")

	// Two posts: the older of the two newest counts, in any order
	require.Equal(t, 90*day+window, RemoteProfileActiveUntil([]int64{80 * day, 100 * day, 90 * day}, nil))

	// Four boosts: the fourth newest counts
	require.Equal(t, 97*day+window, RemoteProfileActiveUntil(nil, []int64{100 * day, 99 * day, 98 * day, 97 * day, 10 * day}))

	// Either one is enough, and the later of the two wins
	require.Equal(t, 97*day+window, RemoteProfileActiveUntil([]int64{100 * day, 50 * day}, []int64{100 * day, 99 * day, 98 * day, 97 * day}))
}

// TestRemoteProfile_IsRecommendableAt requires consent AND activity, judged on the day of the recommendation
func TestRemoteProfile_IsRecommendableAt(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	profile := NewRemoteProfile()
	profile.ApplyActor(streams.NewDocument(eligibleActor()))
	require.True(t, profile.HasConsent())

	// Never active
	require.False(t, profile.IsRecommendableAt(now))

	// Two posts, the older ten days ago: active today, and for 35 more days
	profile.ActiveUntil = RemoteProfileActiveUntil([]int64{now.Add(-24 * time.Hour).Unix(), now.Add(-10 * 24 * time.Hour).Unix()}, nil)
	require.True(t, profile.IsRecommendableAt(now))
	require.True(t, profile.IsRecommendableAt(now.Add(35*24*time.Hour)))
	require.False(t, profile.IsRecommendableAt(now.Add(35*24*time.Hour+time.Second)), "quiet for 45 days")

	// Activity never stands in for consent
	profile.IsOptedOut = true
	require.False(t, profile.IsRecommendableAt(now))
}

// TestRemoteProfile_IsGone says which refusals mean an account is gone: a 410, or a run of 404s, and never a 401 or a 403
func TestRemoteProfile_IsGone(t *testing.T) {

	table := []struct {
		name        string
		unavailable bool
		code        int
		count       int
		expected    bool
	}{
		{"available", false, 410, 9, false},
		{"gone", true, 410, 1, true},
		{"one 404", true, 404, 1, false},
		{"two 404s", true, 404, RemoteProfileGoneAfter - 1, false},
		{"a run of 404s", true, 404, RemoteProfileGoneAfter, true},
		{"a longer run", true, 404, RemoteProfileGoneAfter + 5, true},
		{"unauthorized", true, 401, 99, false},
		{"forbidden", true, 403, 99, false},
		{"no code stored", true, 0, 99, false},
	}

	for _, item := range table {
		profile := NewRemoteProfile()
		profile.IsUnavailable = item.unavailable
		profile.UnavailableCode = item.code
		profile.UnavailableCount = item.count

		if profile.IsGone() != item.expected {
			t.Errorf("%s: expected gone=%v", item.name, item.expected)
		}
	}
}
