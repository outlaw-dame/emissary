package model

import (
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
)

// expandTerm resolves a term through a list of contexts the way a JSON-LD processor does: a later
// definition replaces an earlier one, and a compact IRI expands through its prefix.  It also returns the
// term's @type.
func expandTerm(t *testing.T, contexts []any, term string) (string, string) {

	t.Helper()

	terms := map[string]any{}
	for _, context := range contexts {
		if definitions, isMap := context.(map[string]any); isMap {
			maps.Copy(terms, definitions)
		}
	}

	definition := terms[term]
	termType := ""

	if object, isMap := definition.(map[string]any); isMap {
		definition = object["@id"]
		termType, _ = object["@type"].(string)
	}

	value, _ := definition.(string)

	if prefix, suffix, found := strings.Cut(value, ":"); found && !strings.HasPrefix(suffix, "//") {
		if base, isString := terms[prefix].(string); isString {
			return base + suffix, termType
		}
	}

	return value, termType
}

// asJSONMap marshals a document and reads it back, as another server would see it
func asJSONMap(t *testing.T, document mapof.Any) map[string]any {

	t.Helper()

	encoded, err := json.Marshal(document)
	require.NoError(t, err)

	result := map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &result))
	return result
}

// TestRobotsDirectives writes noindex and the AI-use signals in a fixed order, and nothing when nothing is refused
func TestRobotsDirectives(t *testing.T) {
	require.Equal(t, "noindex, noai, noimageai", RobotsDirectives(false, false))
	require.Equal(t, "noai, noimageai", RobotsDirectives(true, false))
	require.Equal(t, "noindex", RobotsDirectives(false, true))
	require.Equal(t, "", RobotsDirectives(true, true))

	require.Equal(t, "train-ai=n", ContentUsage(false))
	require.Equal(t, "", ContentUsage(true))
}

// TestParseRobotsDirectives reads a remote value loosely and keeps only directive tokens
func TestParseRobotsDirectives(t *testing.T) {
	require.Equal(t, []string{"noai", "noimageai"}, ParseRobotsDirectives("noai, noimageai"))
	require.Equal(t, []string{"noindex", "nofollow"}, ParseRobotsDirectives(" NoIndex ,NOFOLLOW,noindex,, "))
	require.Equal(t, []string{"noindex"}, ParseRobotsDirectives("googlebot: noindex"))
	require.Equal(t, []string{}, ParseRobotsDirectives(""))
	require.Len(t, ParseRobotsDirectives(strings.Repeat("a,b,c,d,e,f,g,h,i,j,k,l,m,n,o,p,q,r,", 3)), robotsMaxDirectives)

	require.True(t, RobotsRefusesRecommendation([]string{"noai"}))
	require.True(t, RobotsRefusesRecommendation([]string{"noindex"}))
	require.True(t, RobotsRefusesRecommendation([]string{"none"}))
	require.False(t, RobotsRefusesRecommendation([]string{"noimageai"}), "image training alone is not a refusal to be recommended")
	require.False(t, RobotsRefusesRecommendation([]string{"nofollow"}))
	require.False(t, RobotsRefusesRecommendation(nil))
}

// TestUser_JSONLD_ConsentSignals publishes searchableBy and xRobotsTag from the User's settings, SPC only
// when asked for, and declares every term inline with the IRI its readers expect
func TestUser_JSONLD_ConsentSignals(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	// The defaults: not searchable, no AI training, no SPC
	document := asJSONMap(t, user.GetJSONLD())
	require.Equal(t, []any{"https://example.test/@me"}, document[PropertySearchableBy], "FEP-268d's placeholder for nobody else, never []")
	require.Equal(t, "noindex, noai, noimageai", document[PropertyXRobotsTag])
	require.NotContains(t, document, PropertySPC)
	require.Equal(t, false, document[vocab.PropertyTootIndexable], "searchableBy and indexable agree")

	// A searchable User who allows AI training publishes the public and no robots value
	user.IsIndexable = true
	user.AllowAITraining = true
	document = asJSONMap(t, user.GetJSONLD())
	require.Equal(t, []any{vocab.NamespaceActivityStreamsPublic}, document[PropertySearchableBy])
	require.NotContains(t, document, PropertyXRobotsTag)

	// Searchable, but no AI training
	user.AllowAITraining = false
	require.Equal(t, "noai, noimageai", asJSONMap(t, user.GetJSONLD())[PropertyXRobotsTag])

	// SPC only when the User turned it on
	user.PrivacyOptOut = true
	require.Equal(t, float64(1), asJSONMap(t, user.GetJSONLD())[PropertySPC])

	// Every term is declared inline, and expands to the IRI its readers use
	contexts := asJSONMap(t, user.GetJSONLD())["@context"].([]any)

	iri, termType := expandTerm(t, contexts, PropertySearchableBy)
	require.Equal(t, "http://fedibird.com/ns#searchableBy", iri)
	require.Equal(t, "@id", termType, "searchableBy's values are ids")

	iri, _ = expandTerm(t, contexts, PropertyXRobotsTag)
	require.Equal(t, "https://w3id.org/fep/5e53#xRobotsTag", iri)

	iri, _ = expandTerm(t, contexts, PropertySPC)
	require.Equal(t, "https://w3id.org/fep/5e53#SPC", iri)

	// The earlier terms still expand as before
	iri, _ = expandTerm(t, contexts, "indexable")
	require.Equal(t, "http://joinmastodon.org/ns#indexable", iri)

	// No remote context is named for the new terms: only the contexts that were there before are strings
	for _, context := range contexts {
		if name, isString := context.(string); isString {
			require.NotContains(t, name, "268d")
			require.NotContains(t, name, "5e53")
			require.NotContains(t, name, "fedibird")
		}
	}
}

// TestUser_JSONLD_ConsentSignalsDeterministic builds the same actor document every time, so the fingerprint
// sends no Update unless a setting changed
func TestUser_JSONLD_ConsentSignalsDeterministic(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"
	user.PrivacyOptOut = true

	first, err := json.Marshal(user.GetJSONLD())
	require.NoError(t, err)

	for range 10 {
		again, err := json.Marshal(user.GetJSONLD())
		require.NoError(t, err)
		require.Equal(t, string(first), string(again))
	}
}

// TestApplyConsentSignals declares the terms whatever shape the @context had, and adds nothing for no signals
func TestApplyConsentSignals(t *testing.T) {

	signals := mapof.Any{PropertyXRobotsTag: "noai, noimageai"}

	document := mapof.Any{vocab.AtContext: vocab.ContextTypeActivityStreams}
	ApplyConsentSignals(document, signals)
	require.Equal(t, sliceof.Any{vocab.ContextTypeActivityStreams, ContextConsentSignals}, document[vocab.AtContext])
	require.Equal(t, "noai, noimageai", document[PropertyXRobotsTag])

	document = mapof.Any{vocab.AtContext: sliceof.Any{vocab.ContextTypeActivityStreams}}
	ApplyConsentSignals(document, signals)
	require.Equal(t, sliceof.Any{vocab.ContextTypeActivityStreams, ContextConsentSignals}, document[vocab.AtContext])

	document = mapof.Any{}
	ApplyConsentSignals(document, signals)
	require.Equal(t, sliceof.Any{vocab.ContextTypeActivityStreams, ContextConsentSignals}, document[vocab.AtContext])

	document = mapof.Any{vocab.AtContext: vocab.ContextTypeActivityStreams}
	ApplyConsentSignals(document, nil)
	require.Equal(t, mapof.Any{vocab.AtContext: vocab.ContextTypeActivityStreams}, document, "no signals, no change")

	// An activity repeats how the content may be used, never who may find it
	object := mapof.Any{PropertySearchableBy: []string{"x"}, PropertyXRobotsTag: "noai", PropertySPC: 1}
	require.Equal(t, mapof.Any{PropertyXRobotsTag: "noai", PropertySPC: 1}, ActivityConsentSignals(object))
	require.Empty(t, ActivityConsentSignals(mapof.Any{}))
}

// TestDirectMessageConsentSignals keeps a direct message out of search, and follows the AI and SPC settings
func TestDirectMessageConsentSignals(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"
	user.IsIndexable = true

	signals := DirectMessageConsentSignals(&user)
	require.Equal(t, []string{"https://example.test/@me"}, signals[PropertySearchableBy])
	require.Equal(t, "noindex, noai, noimageai", signals[PropertyXRobotsTag])
	require.NotContains(t, signals, PropertySPC)

	user.AllowAITraining = true
	user.PrivacyOptOut = true
	signals = DirectMessageConsentSignals(&user)
	require.Equal(t, "noindex", signals[PropertyXRobotsTag])
	require.Equal(t, 1, signals[PropertySPC])
}
