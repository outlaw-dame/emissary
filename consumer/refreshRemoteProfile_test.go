package consumer

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestRefreshRemoteProfile_Priority keeps a crawl's many fetches in storage, behind user-facing work
func TestRefreshRemoteProfile_Priority(t *testing.T) {

	task := queue.NewTask("RefreshRemoteProfile", mapof.Any{})
	task.Priority = -1

	require.NoError(t, PreProcessor(&task))

	// RULE: Assert the EXACT value.  A name that matches no case leaves Priority at the -1 sentinel.
	require.Equal(t, 64, task.Priority)
}

// TestRefreshRemoteProfile_RequiresActor fails permanently, before touching the factory, without an actor
func TestRefreshRemoteProfile_RequiresActor(t *testing.T) {
	result := RefreshRemoteProfile(nil, nil, mapof.Any{})
	require.Equal(t, queue.Failure(nil).Status, result.Status)
}
