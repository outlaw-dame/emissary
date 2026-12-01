package model

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/tools/asnormalizer"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
)

// TestUser_CanFeature_RoundTrips publishes canFeature from IsDiscoverable and reads it back the way this
// server reads every remote actor (canFeaturePublicly, through asnormalizer and RemoteProfile.ApplyActor),
// after a trip through JSON as it would cross the wire.  A discoverable User reads as TRUE, and any other as
// FALSE, never as "not published".
func TestUser_CanFeature_RoundTrips(t *testing.T) {

	for _, discoverable := range []bool{true, false} {

		user := NewUser()
		user.ProfileURL = "https://example.test/@writer"
		user.Username = "writer"
		user.IsDiscoverable = discoverable

		// Across the wire
		asJSON, err := json.Marshal(user.GetJSONLD())
		require.NoError(t, err)

		received := map[string]any{}
		require.NoError(t, json.Unmarshal(asJSON, &received))

		// The reading side, directly
		direct := canFeaturePublicly(streams.NewDocument(received))
		require.NotNil(t, direct, "discoverable=%v", discoverable)
		require.Equal(t, discoverable, *direct, "discoverable=%v", discoverable)

		// The reading side, as RefreshRemoteProfile reads an actor: through the normalizer first
		normalized := streams.NewDocument(asnormalizer.Actor(streams.NewDocument(received)))

		profile := NewRemoteProfile()
		profile.ApplyActor(normalized)
		require.NotNil(t, profile.CanFeature, "discoverable=%v", discoverable)
		require.Equal(t, discoverable, *profile.CanFeature, "discoverable=%v", discoverable)
		require.NotNil(t, profile.Discoverable)
		require.Equal(t, discoverable, *profile.Discoverable)

		// A User who is not discoverable names only themself, never an empty list
		if !discoverable {
			policy := received["interactionPolicy"].(map[string]any)["canFeature"].(map[string]any)
			require.Equal(t, []any{"https://example.test/@writer"}, policy["automaticApproval"])
		}
	}
}

// TestUser_JSONLD_CanFeatureTermsExpand resolves the interaction policy terms through the actor's own @context to
// the IRIs Mastodon 4.6 writes: interactionPolicy and automaticApproval under GoToSocial's namespace, and
// canFeature under FEP-7aa9's
func TestUser_JSONLD_CanFeatureTermsExpand(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	contexts, ok := user.GetJSONLD()["@context"].(sliceof.Any)
	require.True(t, ok)

	terms := map[string]any{}
	for _, context := range contexts {
		if definitions, isMap := context.(map[string]any); isMap {
			maps.Copy(terms, definitions)
		}
	}

	expand := func(term string) string {

		definition := terms[term]

		if object, isMap := definition.(map[string]any); isMap {
			definition = object["@id"]
		}

		value, _ := definition.(string)

		if prefix, suffix, found := strings.Cut(value, ":"); found && !strings.HasPrefix(suffix, "//") {
			if base, isString := terms[prefix].(string); isString {
				return base + suffix
			}
		}

		return value
	}

	require.Equal(t, "https://gotosocial.org/ns#interactionPolicy", expand(vocab.PropertyInteractionPolicy))
	require.Equal(t, "https://gotosocial.org/ns#automaticApproval", expand(vocab.PropertyAutomaticApproval))
	require.Equal(t, "https://w3id.org/fep/7aa9#canFeature", expand(PropertyCanFeature))

	// The Mastodon terms published before this must still expand as they did
	require.Equal(t, "http://joinmastodon.org/ns#discoverable", expand("discoverable"))
}

// TestUser_IsPublication reads the account type: writers, journalists, creators, and organizations are
// publications, and a standard or unknown account is not
func TestUser_IsPublication(t *testing.T) {

	user := NewUser()
	require.False(t, user.IsPublication())

	for _, accountType := range PublicationAccountTypes() {
		user.AccountType = accountType
		require.True(t, user.IsPublication(), accountType)
	}

	user.AccountType = "something-new"
	require.False(t, user.IsPublication())
}
