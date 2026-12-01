package consumer

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestSnapshotBookmark_Priority confirms that a saved post is copied promptly after the save commits
func TestSnapshotBookmark_Priority(t *testing.T) {

	task := queue.NewTask("SnapshotBookmark", mapof.Any{})
	task.Priority = -1

	require.NoError(t, PreProcessor(&task))

	// RULE: Assert the EXACT value.  A name that matches no case leaves Priority at the -1 sentinel.
	require.Equal(t, 16, task.Priority)
}

// TestSnapshotBookmark_RequiresURL fails permanently, before touching the factory, without a URL
func TestSnapshotBookmark_RequiresURL(t *testing.T) {

	result := SnapshotBookmark(nil, nil, nil, mapof.Any{})
	require.Equal(t, queue.Failure(nil).Status, result.Status)
	require.Error(t, result.Error)
}
