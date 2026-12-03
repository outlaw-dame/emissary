package mastodon

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
)

// https://docs.joinmastodon.org/methods/preferences/
func GetPreferences(serverFactory *server.Factory) func(model.Authorization, txn.GetPreferences) (object.Preferences, error) {

	const location = "handler.mastodon.GetPreferences"

	return func(auth model.Authorization, t txn.GetPreferences) (object.Preferences, error) {

		result := object.Preferences{
			PostingDefaultVisibility:  "public",
			PostingDefaultSensitive:   false,
			PostingDefaultLanguage:    "",
			PostingDefaultQuotePolicy: model.MastodonQuotePolicy(""),
			ReadingExpandMedia:        "default",
			ReadingExpandSpoilers:     false,
		}

		// The User's own default for who may quote new posts.  A User who cannot be read keeps Mastodon's
		// default ("public"), so a client always gets a value it knows.
		if auth.UserID.IsZero() {
			return result, nil
		}

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return result, nil
		}

		defer cancel()

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			derp.Report(derp.Wrap(err, location, "Loading User", auth.UserID))
			return result, nil
		}

		result.PostingDefaultQuotePolicy = model.MastodonQuotePolicy(user.QuotePolicy)
		return result, nil
	}
}
