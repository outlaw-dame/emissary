package model

import (
	"fmt"
	"testing"

	"github.com/benpate/hannibal/vocab"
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
	require.Contains(t, jsonld["@context"], ContextFeaturedTags)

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
