package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
)

// recordingQueuer notes which accounts were queued for a swap on Recommends lists
type recordingQueuer struct {
	queued []string
}

func (queuer *recordingQueuer) QueueFollowMove(_ data.Session, oldActorID string) {
	queuer.queued = append(queuer.queued, oldActorID)
}

// TestAcceptMoveTarget pins when a Move activity reaches the Recommends lists: only for a destination that is an
// actor and lists the mover in `alsoKnownAs`, and then only the mover's address is queued
func TestAcceptMoveTarget(t *testing.T) {

	const (
		oldURL = "https://old.example/users/a"
		newURL = "https://new.example/users/a"
	)

	target := func(document mapof.Any) streams.Document { return streams.NewDocument(document) }

	t.Run("AgreeingDestinationQueuesTheOldAccountOnly", func(t *testing.T) {
		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(mapof.Any{"id": newURL, "type": "Person", "alsoKnownAs": []string{oldURL}}), oldURL, newURL)
		require.NoError(t, err)
		require.Equal(t, []string{oldURL}, queuer.queued)
	})

	t.Run("LocalUserThatListsTheMoverQueuesTheOldAccount", func(t *testing.T) {
		user := model.NewUser()
		user.ProfileURL = newURL
		user.AlsoKnownAs = sliceof.String{oldURL}

		queuer := &recordingQueuer{}
		require.NoError(t, acceptMoveTarget(nil, queuer, target(user.GetJSONLD()), oldURL, newURL))
		require.Equal(t, []string{oldURL}, queuer.queued)
	})

	t.Run("LocalUserThatDoesNotListTheMoverQueuesNothing", func(t *testing.T) {
		user := model.NewUser()
		user.ProfileURL = newURL
		user.AlsoKnownAs = sliceof.String{"https://elsewhere.example/users/b"}

		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(user.GetJSONLD()), oldURL, newURL)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.Empty(t, queuer.queued)

		// A User that only says it moved elsewhere does not claim the mover either
		user.AlsoKnownAs = nil
		user.MovedTo = oldURL
		err = acceptMoveTarget(nil, queuer, target(user.GetJSONLD()), oldURL, newURL)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.Empty(t, queuer.queued)
	})

	t.Run("DestinationThatDoesNotClaimTheMoverQueuesNothing", func(t *testing.T) {
		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(mapof.Any{"id": newURL, "type": "Person", "alsoKnownAs": []string{"https://elsewhere.example/users/b"}}), oldURL, newURL)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.Empty(t, queuer.queued)
	})

	t.Run("DestinationWithNoAliasesQueuesNothing", func(t *testing.T) {
		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(mapof.Any{"id": newURL, "type": "Person"}), oldURL, newURL)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.Empty(t, queuer.queued)
	})

	t.Run("DestinationThatIsNotAnActorQueuesNothing", func(t *testing.T) {
		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(mapof.Any{"id": newURL, "type": "Note", "alsoKnownAs": []string{oldURL}}), oldURL, newURL)
		require.True(t, derp.IsBadRequest(err), "%v", err)
		require.Empty(t, queuer.queued)
	})

	t.Run("DestinationThatAnswersUnderAnotherIDQueuesNothing", func(t *testing.T) {
		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(mapof.Any{"id": "https://new.example/users/other", "type": "Person", "alsoKnownAs": []string{oldURL}}), oldURL, newURL)
		require.True(t, derp.IsBadRequest(err), "%v", err)
		require.Empty(t, queuer.queued)
	})

	t.Run("MoveToItselfQueuesNothing", func(t *testing.T) {
		queuer := &recordingQueuer{}
		err := acceptMoveTarget(nil, queuer, target(mapof.Any{"id": oldURL, "type": "Person", "alsoKnownAs": []string{oldURL}}), oldURL, oldURL)
		require.True(t, derp.IsBadRequest(err), "%v", err)
		require.Empty(t, queuer.queued)
	})
}
