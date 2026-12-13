package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestSavedCollection_Priority keeps both tasks in storage at the system tier.  Assert the exact value: a name
// that matches no case leaves the -1 sentinel, which would pass any "low enough" check.
func TestSavedCollection_Priority(t *testing.T) {

	for _, name := range []string{service.TaskSavedCollectionIndex, service.TaskSavedCollectionMember} {
		task := queue.NewTask(name, mapof.Any{})
		task.Priority = -1

		require.NoError(t, PreProcessor(&task))
		require.Equal(t, 512, task.Priority, name)
	}
}

// TestSavedCollection_TaskNames pins the names that stored tasks carry
func TestSavedCollection_TaskNames(t *testing.T) {
	require.Equal(t, "SavedCollection-Index", service.TaskSavedCollectionIndex)
	require.Equal(t, "SavedCollection-Member", service.TaskSavedCollectionMember)
}

// TestSavedCollectionMember_RequiresAnActor is a permanent failure: no retry can supply the actor
func TestSavedCollectionMember_RequiresAnActor(t *testing.T) {
	result := SavedCollectionMember(nil, mapof.Any{"hostname": "example.com"})
	require.Error(t, result.Error)
	require.Equal(t, queue.Failure(nil).Status, result.Status)
}
