package service

import (
	"time"

	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// pendingFollowing is a Following whose Follow went out but whose Accept has not come back
func pendingFollowing() model.Following {
	following := unacceptedFollowing(1_800_000_000)
	following.Status = model.FollowingStatusLoading
	following.URL = "https://relay.example/@fediverse"
	following.ProfileURL = "https://relay.example/tag/fediverse"
	return following
}

// TestFollowing_Disconnect_PendingSendsUndo confirms that unfollowing a request nobody has answered
// cancels it, with an Undo that names the same Follow id and the same actor that Connect sent.
func TestFollowing_Disconnect_PendingSendsUndo(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()

	service.Disconnect(session, &following)

	queued := tasks.Drain()
	require.Len(t, queued, 1)
	require.Equal(t, sender.OutboxSendToAllRecipients, queued[0].Name)

	undo := queued[0].Arguments
	require.Equal(t, vocab.ActivityTypeUndo, undo.GetString(vocab.PropertyType))
	require.Equal(t, "https://emissary.example/@"+following.UserID.Hex(), undo.GetString(vocab.PropertyActor))

	follow, ok := undo[vocab.PropertyObject].(mapof.Any)
	require.True(t, ok)
	require.Equal(t, vocab.ActivityTypeFollow, follow.GetString(vocab.PropertyType))
	require.Equal(t, service.ActivityPubID(&following), follow.GetString(vocab.PropertyID))
	require.Equal(t, service.ActivityPubActorID(&following), follow.GetString(vocab.PropertyActor))

	// The object is the resolved actor, not the human-facing URL the user typed
	require.Equal(t, "https://relay.example/tag/fediverse", follow.GetString(vocab.PropertyObject))
	require.Equal(t, []string{"https://relay.example/tag/fediverse"}, undo[vocab.PropertyTo])
}

// TestFollowing_Disconnect_PolledPendingSendsUndo covers a request that outlived the first poll.
// The poll marks the record successful without an answer, and unfollowing must still cancel it.
func TestFollowing_Disconnect_PolledPendingSendsUndo(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()
	following.Status = model.FollowingStatusSuccess

	service.Disconnect(session, &following)

	queued := tasks.Drain()
	require.Len(t, queued, 1)
	require.Equal(t, vocab.ActivityTypeUndo, queued[0].Arguments.GetString(vocab.PropertyType))
}

// TestFollowing_Disconnect_AcceptedSendsUndo keeps the existing behavior for an accepted follow
func TestFollowing_Disconnect_AcceptedSendsUndo(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()
	following.Method = model.FollowingMethodActivityPub
	following.Status = model.FollowingStatusSuccess

	service.Disconnect(session, &following)
	require.Len(t, tasks.Drain(), 1)
}

// TestFollowing_Disconnect_SendsNothing covers the follows that no remote server is holding
func TestFollowing_Disconnect_SendsNothing(t *testing.T) {

	declined := pendingFollowing()
	declined.Method = model.FollowingMethodPoll
	declined.Declined = true

	polled := pendingFollowing()
	polled.Method = model.FollowingMethodPoll
	polled.Status = model.FollowingStatusSuccess

	failed := pendingFollowing()
	failed.Status = model.FollowingStatusFailure

	unresolved := pendingFollowing()
	unresolved.ProfileURL = ""

	legacy := pendingFollowing()
	legacy.Method = "WEBSUB"
	legacy.Status = model.FollowingStatusSuccess

	tests := map[string]model.Following{
		"legacy":     legacy,
		"declined":   declined,
		"polled":     polled,
		"failed":     failed,
		"unresolved": unresolved,
	}

	for name, following := range tests {
		t.Run(name, func(t *testing.T) {
			service, session, tasks := newAcceptTestService()
			service.Disconnect(session, &following)
			require.Empty(t, tasks.Drain())
		})
	}
}

// TestFollowing_AsJSONLD_FallsBackToURL covers a Following that never resolved its actor
func TestFollowing_AsJSONLD_FallsBackToURL(t *testing.T) {

	service, _, _ := newAcceptTestService()
	following := pendingFollowing()
	following.ProfileURL = ""

	require.Equal(t, following.URL, service.AsJSONLD(&following).GetString(vocab.PropertyObject))
}

// TestFollowing_Refollow only restarts a declined request
func TestFollowing_Refollow_LeavesOthersAlone(t *testing.T) {

	service, session, tasks := newAcceptTestService()

	for _, method := range []string{"", model.FollowingMethodActivityPub, model.FollowingMethodPoll} {
		following := pendingFollowing()
		following.Method = method

		require.NoError(t, service.Refollow(session, &following))
		require.Equal(t, method, following.Method)
	}

	require.Empty(t, tasks.Drain())
}

// TestFollowing_FollowExisting_LeavesFollowsAlone confirms that following again changes nothing
// for a follow that is pending (even after a poll) or accepted, and sends nothing.
func TestFollowing_FollowExisting_LeavesFollowsAlone(t *testing.T) {

	service, session, tasks := newAcceptTestService()

	for _, status := range []string{model.FollowingStatusLoading, model.FollowingStatusSuccess} {
		for _, method := range []string{"", model.FollowingMethodActivityPub, model.FollowingMethodPoll} {
			following := pendingFollowing()
			following.Status = status
			following.Method = method

			require.NoError(t, service.FollowExisting(session, &following))
			require.Equal(t, status, following.Status)
			require.Equal(t, method, following.Method)
		}
	}

	require.Empty(t, tasks.Drain())
}

// TestFollowing_ResendFollowOnResume covers which blocked rows get a Follow when the user follows
// again.  A request that was still pending when it was blocked used to get nothing until a poll.
func TestFollowing_ResendFollowOnResume(t *testing.T) {

	// Pending: no method yet, but the actor is resolved
	t.Run("pending row sends its Follow at once", func(t *testing.T) {
		service, session, tasks := newAcceptTestService()
		following := pendingFollowing()
		following.Status = model.FollowingStatusBlocked

		service.resendFollowOnResume(session, &following)

		queued := tasks.Drain()
		require.Len(t, queued, 1)
		require.Equal(t, sender.OutboxSendToAllRecipients, queued[0].Name)

		follow := queued[0].Arguments
		require.Equal(t, vocab.ActivityTypeFollow, follow.GetString(vocab.PropertyType))
		require.Equal(t, service.ActivityPubID(&following), follow.GetString(vocab.PropertyID))
		require.Equal(t, service.ActivityPubActorID(&following), follow.GetString(vocab.PropertyActor))
		require.Equal(t, "https://relay.example/tag/fediverse", follow.GetString(vocab.PropertyObject))
		require.Equal(t, []string{"https://relay.example/tag/fediverse"}, follow[vocab.PropertyTo])
	})

	t.Run("accepted ActivityPub row still sends its Follow", func(t *testing.T) {
		service, session, tasks := newAcceptTestService()
		following := pendingFollowing()
		following.Status = model.FollowingStatusBlocked
		following.Method = model.FollowingMethodActivityPub

		service.resendFollowOnResume(session, &following)
		require.Len(t, tasks.Drain(), 1)
	})

	t.Run("polled row has nobody to ask", func(t *testing.T) {
		service, session, tasks := newAcceptTestService()
		following := pendingFollowing()
		following.Status = model.FollowingStatusBlocked
		following.Method = model.FollowingMethodPoll

		service.resendFollowOnResume(session, &following)
		require.Empty(t, tasks.Drain())
	})

	t.Run("row that never resolved an actor sends nothing", func(t *testing.T) {
		service, session, tasks := newAcceptTestService()
		following := pendingFollowing()
		following.Status = model.FollowingStatusBlocked
		following.ProfileURL = ""

		service.resendFollowOnResume(session, &following)
		require.Empty(t, tasks.Drain())
	})
}

// TestFollowing_Disconnect_UndoWaitsForFreshFollow checks the ordering of a quick follow then
// unfollow.  The Follow task is queued with no delay, so the Undo must start later, or the remote
// server can see the Undo first and then keep the Follow.
func TestFollowing_Disconnect_UndoWaitsForFreshFollow(t *testing.T) {

	t.Run("a follow created just now delays the Undo", func(t *testing.T) {
		service, session, tasks := newAcceptTestService()
		following := pendingFollowing()
		following.CreateDate = time.Now().UnixMilli()

		service.Disconnect(session, &following)

		queued := tasks.Drain()
		require.Len(t, queued, 1)

		// Allow a second either way for the clock ticking between the two time.Now calls
		start := time.Unix(queued[0].StartDate, 0)
		require.WithinDuration(t, time.Now().Add(time.Duration(followUndoSettle)*time.Second), start, 2*time.Second)
	})

	t.Run("an old follow is undone at once", func(t *testing.T) {
		service, session, tasks := newAcceptTestService()
		following := pendingFollowing()
		following.CreateDate = time.Now().Add(-time.Hour).UnixMilli()

		service.Disconnect(session, &following)

		queued := tasks.Drain()
		require.Len(t, queued, 1)
		require.WithinDuration(t, time.Now(), time.Unix(queued[0].StartDate, 0), 2*time.Second)
	})
}

// TestUndoDelay pins the arithmetic, including a creation date in the future.
func TestUndoDelay(t *testing.T) {

	const now = int64(1_800_000_000)

	at := func(secondsAgo int64) *model.Following {
		following := model.NewFollowing()
		following.CreateDate = (now - secondsAgo) * 1000
		return &following
	}

	require.Equal(t, followUndoSettle, undoDelay(at(0), now))
	require.Equal(t, followUndoSettle-10, undoDelay(at(10), now))
	require.Equal(t, int64(0), undoDelay(at(followUndoSettle), now))
	require.Equal(t, int64(0), undoDelay(at(3600), now))
	require.Equal(t, followUndoSettle, undoDelay(at(-3600), now), "clock skew must not stretch the wait")
}
