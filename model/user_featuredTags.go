package model

import "net/url"

// FeaturedTagsMax is the most hashtags a User features, as Mastodon allows (FeaturedTag::LIMIT)
const FeaturedTagsMax = 10

// PropertyFeaturedTags is the actor property naming the featured-hashtags collection (toot:featuredTags)
const PropertyFeaturedTags = "featuredTags"

// mastodonNamespace is the namespace Mastodon itself writes into every context it publishes.  It is http, never
// https, and a JSON-LD reader compares the expanded IRIs as strings.
const mastodonNamespace = "http://joinmastodon.org/ns#"

// ContextMastodonTerms declares the Mastodon terms the User actor publishes exactly as Mastodon does
// (app/helpers/context_helper.rb), so a JSON-LD reader expands them to http://joinmastodon.org/ns#...
// hannibal's toot context maps the "toot" prefix to https://joinmastodon.org/ns#, so through it alone
// discoverable and indexable expand to IRIs that Mastodon's reader does not know, and it does not define
// featuredTags at all.  It must come after vocab.ContextTypeToot in the actor's @context, because a later
// definition of a term replaces an earlier one.
var ContextMastodonTerms = map[string]any{
	"discoverable":       map[string]any{"@id": mastodonNamespace + "discoverable"},
	"indexable":          map[string]any{"@id": mastodonNamespace + "indexable"},
	PropertyFeaturedTags: map[string]any{"@id": mastodonNamespace + "featuredTags", "@type": "@id"},
}

// ContextHashtag declares the Hashtag type as Mastodon does in every document that carries one
var ContextHashtag = map[string]any{"Hashtag": "as:Hashtag"}

// FeaturedTagURL returns a link to the User's posts with one hashtag.  It is the hashtag's link where
// the User's outbox Template defines a tagUrl, and otherwise the User's profile filtered by the tag, so
// the Mastodon API never answers a featured tag with an empty url.
func (user *User) FeaturedTagURL(tag string) string {

	if href := HashtagURL(user.Host(), user.TagURL, tag); href != "" {
		return href
	}

	profileURL := user.ProfileURL

	if profileURL == "" {
		profileURL = user.Host() + "/@" + user.Username
	}

	return profileURL + "?tag=" + url.QueryEscape(tag)
}

// FeaturedTagsCollectionJSONLD returns the featuredTags collection as Mastodon publishes it: an unordered
// Collection of Hashtag objects, each named "#tag", with a link to the tag where this User's outbox
// Template defines one.  Mastodon reads only the names, and at most ten of them.
func (user *User) FeaturedTagsCollectionJSONLD() map[string]any {

	tags := user.FeaturedTags()
	items := make([]any, 0, len(tags))
	serverURL := user.Host()

	for _, tag := range tags {

		hashtag := map[string]any{
			"type": "Hashtag",
			"name": "#" + tag,
		}

		if href := HashtagURL(serverURL, user.TagURL, tag); href != "" {
			hashtag["href"] = href
		}

		items = append(items, hashtag)
	}

	return map[string]any{
		"@context":   []any{"https://www.w3.org/ns/activitystreams", ContextHashtag},
		"id":         user.ActivityPubFeaturedTagsURL(),
		"type":       "Collection",
		"totalItems": len(items),
		"items":      items,
	}
}
