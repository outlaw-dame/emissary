package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestFollowing_FollowState(t *testing.T) {

	tests := []struct {
		name      string
		method    string
		status    string
		declined  bool
		deleted   bool
		state     string
		following bool
		requested bool
	}{
		{name: "new, no answer yet", status: FollowingStatusNew, state: FollowStatePending, requested: true},
		{name: "loading, no answer yet", status: FollowingStatusLoading, state: FollowStatePending, requested: true},
		{name: "polled once, still no answer", status: FollowingStatusSuccess, state: FollowStatePending, requested: true},
		{name: "paused", status: FollowingStatusPaused, state: FollowStateNone},
		{name: "import pending", status: FollowingStatusImportPending, state: FollowStateNone},
		{name: "accepted over ActivityPub", method: FollowingMethodActivityPub, status: FollowingStatusSuccess, state: FollowStateAccepted, following: true},
		{name: "polled feed", method: FollowingMethodPoll, status: FollowingStatusSuccess, state: FollowStateAccepted, following: true},
		{name: "legacy WebSub feed", method: "WEBSUB", status: FollowingStatusSuccess, state: FollowStateAccepted, following: true},
		{name: "legacy RSS-Cloud feed", method: "RSS-CLOUD", status: FollowingStatusSuccess, state: FollowStateAccepted, following: true},
		{name: "declined", method: FollowingMethodPoll, status: FollowingStatusSuccess, declined: true, state: FollowStateNone},
		{name: "declined before it ever answered", status: FollowingStatusLoading, declined: true, state: FollowStateNone},
		{name: "failed to connect", status: FollowingStatusFailure, state: FollowStateNone},
		{name: "blocked", status: FollowingStatusBlocked, state: FollowStateNone},
		{name: "gone", status: FollowingStatusGone, state: FollowStateNone},
		{name: "deleted while pending", status: FollowingStatusLoading, deleted: true, state: FollowStateNone},
		{name: "deleted after accept", method: FollowingMethodActivityPub, status: FollowingStatusSuccess, deleted: true, state: FollowStateNone},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {

			following := NewFollowing()
			following.ProfileURL = "https://remote.example/users/alice"
			following.Notes = "met at a conference"
			following.Method = test.method
			following.Status = test.status
			following.Declined = test.declined

			if test.deleted {
				following.SetDeleted("test")
			}

			require.Equal(t, test.state, following.FollowState())

			result := following.Toot()
			require.Equal(t, "https://remote.example/users/alice", result.ID)
			require.Equal(t, test.following, result.Following)
			require.Equal(t, test.requested, result.Requested)

			// Following and Requested are never both true
			require.False(t, result.Following && result.Requested)

			// Note and boosts only come with an accepted follow
			require.Equal(t, test.following, result.ShowingReblogs)
			require.Equal(t, test.following, result.Note != "")
		})
	}
}

// TestFollowing_Relocate confirms a moved Following starts over: a decline or accept from the old
// actor must not carry to the new one.
func TestFollowing_Relocate(t *testing.T) {

	following := NewFollowing()
	following.ProfileURL = "https://old.example/users/alice"
	following.Method = FollowingMethodPoll
	following.Status = FollowingStatusSuccess
	following.Declined = true
	following.ErrorCount = 3
	following.StatusMessage = "Follow request declined."

	following.Relocate("https://new.example/users/alice")

	require.Equal(t, "https://new.example/users/alice", following.ProfileURL)
	require.Equal(t, FollowingStatusNew, following.Status)
	require.Empty(t, following.Method)
	require.False(t, following.Declined)
	require.Zero(t, following.ErrorCount)
	require.Empty(t, following.StatusMessage)
	require.Equal(t, FollowStatePending, following.FollowState())
}
