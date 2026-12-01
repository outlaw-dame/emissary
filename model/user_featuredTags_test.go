package model

import (
	"fmt"
	"maps"
	"strings"
	"testing"

	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
)

// TestUser_JSONLD_DiscoverableIsConsent publishes discoverable only when the User opted in.  It was hard-coded
// TRUE, which told every other server that every User had agreed to be featured and recommended.
func TestUser_JSONLD_DiscoverableIsConsent(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"
	user.IsPublic = true

	require.Equal(t, false, user.GetJSONLD()[vocab.PropertyTootDiscoverable], "a public profile is not consent")

	user.IsDiscoverable = true
	require.Equal(t, true, user.GetJSONLD()[vocab.PropertyTootDiscoverable])

	require.False(t, NewUser().IsDiscoverable, "a new User has not opted in")
}

// TestUser_FeaturedTags publishes the profile hashtags, at most ten, as Mastodon's featuredTags
func TestUser_FeaturedTags(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	jsonld := user.GetJSONLD()
	require.Equal(t, "https://example.test/@me/pub/featuredTags", jsonld[PropertyFeaturedTags])
	require.Contains(t, jsonld["@context"], ContextMastodonTerms)

	for i := range 12 {
		user.Hashtags = append(user.Hashtags, fmt.Sprintf("tag%d", i))
	}

	collection := user.FeaturedTagsCollectionJSONLD()
	require.Equal(t, "Collection", collection["type"])
	require.Equal(t, "https://example.test/@me/pub/featuredTags", collection["id"])
	require.Equal(t, FeaturedTagsMax, collection["totalItems"])

	items := collection["items"].([]any)
	require.Len(t, items, FeaturedTagsMax)

	first := items[0].(map[string]any)
	require.Equal(t, "Hashtag", first["type"])
	require.Equal(t, "#tag0", first["name"])
}

// TestUser_JSONLD_MastodonTermsExpand resolves discoverable, indexable, and featuredTags through the actor's
// own @context the way a JSON-LD processor does (a later definition replaces an earlier one, and a compact
// IRI expands through its prefix).  Through hannibal's toot context alone, discoverable and indexable
// expanded to https://joinmastodon.org/ns#..., which no Mastodon reader recognizes.
func TestUser_JSONLD_MastodonTermsExpand(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	contexts, ok := user.GetJSONLD()["@context"].(sliceof.Any)
	require.True(t, ok)

	// Merge every embedded context in order, so the last definition of each term wins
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

	require.Equal(t, "http://joinmastodon.org/ns#discoverable", expand("discoverable"))
	require.Equal(t, "http://joinmastodon.org/ns#indexable", expand("indexable"))
	require.Equal(t, "http://joinmastodon.org/ns#featuredTags", expand(PropertyFeaturedTags))
}

// TestUser_FeaturedTagsCollection_DeclaresHashtag declares the Hashtag type as Mastodon does
func TestUser_FeaturedTagsCollection_DeclaresHashtag(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	require.Equal(t, []any{"https://www.w3.org/ns/activitystreams", map[string]any{"Hashtag": "as:Hashtag"}}, user.FeaturedTagsCollectionJSONLD()["@context"])
}

// TestUser_FeaturedTagURL never answers with an empty url: without a tagUrl it links the profile filtered by the tag
func TestUser_FeaturedTagURL(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.test/@me"

	require.Equal(t, "https://example.test/@me?tag=caf%C3%A9+au+lait", user.FeaturedTagURL("café au lait"))

	user.TagURL = "/search?q="
	require.Equal(t, "https://example.test/search?q=%23cats", user.FeaturedTagURL("cats"))
}
