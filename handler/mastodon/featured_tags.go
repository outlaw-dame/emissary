package mastodon

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
)

// https://docs.joinmastodon.org/methods/featured_tags/
// GetFeaturedTags lists the signed-in User's featured hashtags: their profile hashtags, at most ten.  They are
// edited in the profile's Hashtags field, so POST and DELETE below still refuse.
func GetFeaturedTags(serverFactory *server.Factory) func(model.Authorization, txn.GetFeaturedTags) ([]object.FeaturedTag, error) {

	const location = "handler.mastodon.GetFeaturedTags"

	return func(auth model.Authorization, t txn.GetFeaturedTags) ([]object.FeaturedTag, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return nil, err
		}

		defer cancel()

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			return nil, derp.Wrap(err, location, "Loading User", auth.UserID)
		}

		return featuredTags(&user), nil
	}
}

// featuredTags returns a User's featured hashtags as the Mastodon API shows them
func featuredTags(user *model.User) []object.FeaturedTag {

	tags := user.FeaturedTags()
	result := make([]object.FeaturedTag, 0, len(tags))

	for _, tag := range tags {
		result = append(result, object.FeaturedTag{
			ID:   tag,
			Name: tag,
			URL:  model.HashtagURL(user.Host(), user.TagURL, tag),
		})
	}

	return result
}

// PostFeaturedTag is the Mastodon "feature a tag" endpoint, which Emissary does not implement
func PostFeaturedTag(serverFactory *server.Factory) func(model.Authorization, txn.PostFeaturedTag) (object.FeaturedTag, error) {

	return func(model.Authorization, txn.PostFeaturedTag) (object.FeaturedTag, error) {
		return object.FeaturedTag{}, errNotSupported("handler.mastodon.PostFeaturedTag", "Featured tags")
	}
}

// DeleteFeaturedTag is the Mastodon "unfeature a tag" endpoint, which Emissary does not implement
func DeleteFeaturedTag(serverFactory *server.Factory) func(model.Authorization, txn.DeleteFeaturedTag) (struct{}, error) {

	return func(model.Authorization, txn.DeleteFeaturedTag) (struct{}, error) {
		return struct{}{}, errNoSuch("handler.mastodon.DeleteFeaturedTag", "Featured tag")
	}
}

// GetFeaturedTags_Suggestions implements the Mastodon "suggested featured tags" endpoint, and always returns an empty list
func GetFeaturedTags_Suggestions(serverFactory *server.Factory) func(model.Authorization, txn.GetFeaturedTags_Suggestions) ([]object.FeaturedTag, error) {

	return func(model.Authorization, txn.GetFeaturedTags_Suggestions) ([]object.FeaturedTag, error) {
		return []object.FeaturedTag{}, nil
	}
}
