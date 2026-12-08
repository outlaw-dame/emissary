package mastodon

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
)

// TestApplyFollowing covers what follow, unfollow, and the relationships endpoint report for
// each stage of a follow. The handlers themselves need a full service factory and a database, so
// the part that decides the answer is tested here.
func TestApplyFollowing(t *testing.T) {

	tests := []struct {
		name      string
		method    string
		status    string
		declined  bool
		deleted   bool
		following bool
		requested bool
	}{
		{name: "just followed", status: model.FollowingStatusLoading, requested: true},
		{name: "locked account after the first poll", status: model.FollowingStatusSuccess, requested: true},
		{name: "accepted", method: model.FollowingMethodActivityPub, status: model.FollowingStatusSuccess, following: true},
		{name: "declined", method: model.FollowingMethodPoll, status: model.FollowingStatusSuccess, declined: true},
		{name: "failed to connect", status: model.FollowingStatusFailure},
		{name: "unfollowed", method: model.FollowingMethodActivityPub, status: model.FollowingStatusSuccess, deleted: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {

			following := model.NewFollowing()
			following.ProfileURL = "https://remote.example/users/alice"
			following.Notes = "private note"
			following.Method = test.method
			following.Status = test.status
			following.Declined = test.declined

			if test.deleted {
				following.SetDeleted("test")
			}

			relationship := object.Relationship{ID: "u_abc"}
			applyFollowing(&relationship, following)

			require.Equal(t, "u_abc", relationship.ID)
			require.Equal(t, test.following, relationship.Following)
			require.Equal(t, test.requested, relationship.Requested)
			require.Equal(t, test.following, relationship.Note != "")
		})
	}
}
