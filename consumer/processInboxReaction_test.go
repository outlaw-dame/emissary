package consumer

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestProcessInboxReaction_Priority confirms that a reaction is finished promptly after the inbox commits.
func TestProcessInboxReaction_Priority(t *testing.T) {

	task := queue.NewTask("ProcessInboxReaction", mapof.Any{})
	task.Priority = -1

	require.NoError(t, PreProcessor(&task))

	// RULE: Assert the EXACT value.  A name that matches no case leaves Priority at the -1 sentinel.
	require.Equal(t, 16, task.Priority)
}

// TestProcessInboxReaction_RequiresIDs confirms that a task missing the object or activity can never
// succeed, so it fails permanently before touching the factory or the network.
func TestProcessInboxReaction_RequiresIDs(t *testing.T) {

	for name, args := range map[string]mapof.Any{
		"NoObject":   {"activityId": "https://remote.example/likes/1"},
		"NoActivity": {"objectId": "https://remote.example/posts/1"},
	} {
		t.Run(name, func(t *testing.T) {
			result := ProcessInboxReaction(nil, nil, nil, args)
			require.Equal(t, queue.Failure(nil).Status, result.Status)
			require.Error(t, result.Error)
		})
	}
}
