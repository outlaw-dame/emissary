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

	for _, name := range []string{service.TaskSavedCollectionIndex, service.TaskSavedCollectionMember, service.TaskSavedCollectionReconcile} {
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
	require.Equal(t, "SavedCollection-Reconcile", service.TaskSavedCollectionReconcile)
}

// TestSavedCollectionReconcile_RequiresACollection is a permanent failure: no retry can supply a valid id, and
// a bad one must never reach the database
func TestSavedCollectionReconcile_RequiresACollection(t *testing.T) {

	for _, id := range []string{"", "not-an-id", "{\"$ne\":1}", "0123456789abcdef0123456789abcdeg"} {
		result := SavedCollectionReconcile(nil, mapof.Any{"hostname": "example.com", "collectionId": id})
		require.Error(t, result.Error, id)
		require.Equal(t, queue.Failure(nil).Status, result.Status, id)
	}
}

// TestSavedCollectionMember_RequiresAnActor is a permanent failure: no retry can supply the actor
func TestSavedCollectionMember_RequiresAnActor(t *testing.T) {
	result := SavedCollectionMember(nil, mapof.Any{"hostname": "example.com"})
	require.Error(t, result.Error)
	require.Equal(t, queue.Failure(nil).Status, result.Status)
}
