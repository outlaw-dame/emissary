package activitypub_user

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestReactionTaskArgs confirms that only a followed, unmuted actor's reaction is sent to the newsfeed
func TestReactionTaskArgs(t *testing.T) {

	activity := streams.NewDocument(mapof.Any{
		vocab.PropertyID:     "https://remote.example/boosts/1",
		vocab.PropertyType:   vocab.ActivityTypeAnnounce,
		vocab.PropertyActor:  "https://remote.example/@booster",
		vocab.PropertyObject: "https://remote.example/posts/1",
	})

	following := model.NewFollowing()

	followed := reactionTaskArgs("example.test", "user", activity, &following, false)
	require.Equal(t, following.FollowingID.Hex(), followed.GetString("followingId"))
	require.Equal(t, "example.test", followed.GetString("hostname"))
	require.Equal(t, "user", followed.GetString("userId"))
	require.Equal(t, "https://remote.example/boosts/1", followed.GetString("activityId"))
	require.Equal(t, vocab.ActivityTypeAnnounce, followed.GetString("activityType"))
	require.Equal(t, "https://remote.example/posts/1", followed.GetString("objectId"))
	require.Equal(t, model.OriginTypeAnnounce, followed.GetString("originType"))

	muted := reactionTaskArgs("example.test", "user", activity, &following, true)
	require.NotContains(t, muted, "followingId", "a muted actor's reaction never reaches the newsfeed")
	require.Equal(t, "https://remote.example/posts/1", muted.GetString("objectId"), "but it is still counted")

	notFollowed := reactionTaskArgs("example.test", "user", activity, nil, false)
	require.NotContains(t, notFollowed, "followingId")
}
