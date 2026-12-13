package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestRecommendationFollowMove_Priority keeps the task in storage at the system tier.  Assert the exact value: a
// name that matches no case leaves the -1 sentinel, which would pass any "low enough" check.
func TestRecommendationFollowMove_Priority(t *testing.T) {

	task := queue.NewTask(service.TaskRecommendationFollowMove, mapof.Any{})
	task.Priority = -1

	require.NoError(t, PreProcessor(&task))
	require.Equal(t, 512, task.Priority)
}

// TestRecommendationFollowMove_TaskName pins the name that stored tasks carry
func TestRecommendationFollowMove_TaskName(t *testing.T) {
	require.Equal(t, "Recommendation-FollowMove", service.TaskRecommendationFollowMove)
}

// TestRecommendationFollowMove_RefusesBadArguments is a permanent failure that never reaches the factory: no
// retry can supply a missing account or a valid row id
func TestRecommendationFollowMove_RefusesBadArguments(t *testing.T) {

	cases := []mapof.Any{
		{"hostname": "example.com"},
		{"hostname": "example.com", "actorId": ""},
		{"hostname": "example.com", "actorId": "https://old.example/users/a", "after": "not-an-id"},
		{"hostname": "example.com", "actorId": "https://old.example/users/a", "after": `{"$gt":""}`},
	}

	for _, args := range cases {
		result := RecommendationFollowMove(nil, args)
		require.Error(t, result.Error, args)
		require.Equal(t, queue.Failure(nil).Status, result.Status, args)
	}
}
