package model

// FeaturedTagsMax is the most hashtags a User features, as Mastodon allows (FeaturedTag::LIMIT)
const FeaturedTagsMax = 10

// PropertyFeaturedTags is the actor property naming the featured-hashtags collection (toot:featuredTags)
const PropertyFeaturedTags = "featuredTags"

// ContextFeaturedTags declares featuredTags exactly as Mastodon does (app/helpers/context_helper.rb), so a
// JSON-LD reader expands it to http://joinmastodon.org/ns#featuredTags.  hannibal's toot context does not
// define it, and its toot prefix uses https, which Mastodon's never does.
var ContextFeaturedTags = map[string]any{
	PropertyFeaturedTags: map[string]any{"@id": "http://joinmastodon.org/ns#featuredTags", "@type": "@id"},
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
		"@context":   "https://www.w3.org/ns/activitystreams",
		"id":         user.ActivityPubFeaturedTagsURL(),
		"type":       "Collection",
		"totalItems": len(items),
		"items":      items,
	}
}
