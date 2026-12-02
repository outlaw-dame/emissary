package activitypub_user

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestInboxFeatureConsent_PassesOtherActivitiesThrough leaves every Accept and Reject that does not name one of
// this User's FeatureRequests to the router, without loading its object or touching the database: a nil factory
// here would panic if it were reached
func TestInboxFeatureConsent_PassesOtherActivitiesThrough(t *testing.T) {

	user := model.NewUser()
	user.ProfileURL = "https://local.example/@" + user.UserID.Hex()
	context := Context{user: &user}

	for _, activityType := range []string{"Accept", "Reject"} {

		// An Accept of a Follow names the Following by a URL this server issued
		activity := streams.NewDocument(mapof.Any{
			"type":   activityType,
			"actor":  "https://remote.example/users/bob",
			"object": user.ActivityPubURL() + "/pub/following/65a000000000000000000001",
		})

		handled, err := inbox_FeatureConsent(context, activity, model.RuleDisposition{})
		require.NoError(t, err)
		require.False(t, handled, activityType)

		// Another User's FeatureRequest is not this User's either
		activity = streams.NewDocument(mapof.Any{
			"type":   activityType,
			"actor":  "https://remote.example/users/bob",
			"object": "https://local.example/@someoneelse/pub/featuredCollections/recommends/requests/1",
		})

		handled, err = inbox_FeatureConsent(context, activity, model.RuleDisposition{})
		require.NoError(t, err)
		require.False(t, handled, activityType)
	}

	// Anything else passes through
	handled, err := inbox_FeatureConsent(context, streams.NewDocument(mapof.Any{"type": "Like", "actor": "https://remote.example/users/bob", "object": "https://local.example/x"}), model.RuleDisposition{})
	require.NoError(t, err)
	require.False(t, handled)
}
