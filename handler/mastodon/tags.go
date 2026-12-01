package mastodon

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
)

// https://docs.joinmastodon.org/methods/tags/#follow
//
// PostTag_Follow follows a hashtag for the caller.  Like Mastodon's, it is idempotent and accepts a tag
// this server has never seen.  An invalid name is a 404 (Mastodon's answer); a tag the domain owner
// has blocked is a 403.  The User follows the TAG: posts reach the home timeline as their authors'
// own, through the domain's relay subscription and every followed source (see service.TagFollow).
func PostTag_Follow(serverFactory *server.Factory) func(model.Authorization, txn.PostTag_Follow) (object.Tag, error) {

	const location = "handler.mastodon.PostTag_Follow"

	return func(auth model.Authorization, t txn.PostTag_Follow) (object.Tag, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return object.Tag{}, err
		}

		defer cancel()

		tagFollow, err := factory.TagFollow().Follow(session, auth.UserID, t.ID)

		if err != nil {
			return object.Tag{}, tagError(err, location, t.ID)
		}

		return tagFollow.Toot(factory.Host()), nil
	}
}

// https://docs.joinmastodon.org/methods/tags/#unfollow
//
// PostTag_Unfollow stops the caller following a hashtag.  It is idempotent, and removes from the home
// timeline the posts that only this tag brought.  It answers with the tag as Follow does: the
// spelling the User followed it under, or the normalized value for a tag they did not follow.
func PostTag_Unfollow(serverFactory *server.Factory) func(model.Authorization, txn.PostTag_Unfollow) (object.Tag, error) {

	const location = "handler.mastodon.PostTag_Unfollow"

	return func(auth model.Authorization, t txn.PostTag_Unfollow) (object.Tag, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return object.Tag{}, err
		}

		defer cancel()

		tagFollow, err := factory.TagFollow().Unfollow(session, auth.UserID, t.ID)

		if err != nil {
			return object.Tag{}, tagError(err, location, t.ID)
		}

		// The tag as Follow names it: its stored spelling, never the raw path segment
		result := tagFollow.Toot(factory.Host())
		result.Following = false
		return result, nil
	}
}

// tagError maps a TagFollow error to the API's answer: Mastodon answers 404 for a name that is not a
// valid hashtag, and every other error keeps its own status
func tagError(err error, location string, name string) error {

	if derp.IsBadRequest(err) {
		return derp.NotFound(location, "Record not found", name)
	}

	return derp.Wrap(err, location, "Following hashtag", name)
}
