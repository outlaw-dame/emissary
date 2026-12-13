package consumer

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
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

// TestFollowMoveResult pins what the queue does with each way a run can end: a refused move or a missing
// account is given up on, a server that is down is retried on the queue's backoff, and a throttled server is
// waited on for as long as it said.  The 429 case is also a client error, so the order of the checks matters.
func TestFollowMoveResult(t *testing.T) {

	const actorID = "https://old.example/users/a"

	throttled := derp.HTTPError{Response: derp.HTTPResponseReport{StatusCode: http.StatusTooManyRequests, Header: http.Header{"Retry-After": []string{"30"}}}}

	t.Run("Done", func(t *testing.T) {
		result := followMoveResult(nil, actorID)
		require.Equal(t, queue.ResultStatusSuccess, result.Status)
		require.NoError(t, result.Error)
	})

	t.Run("AMoveThatIsNotRealIsGivenUpOn", func(t *testing.T) {
		result := followMoveResult(derp.Wrap(derp.Forbidden("test", "not claimed"), "test", "wrapped"), actorID)
		require.Equal(t, queue.ResultStatusFailure, result.Status)
		require.Error(t, result.Error)
	})

	t.Run("AnAccountThatIsGoneIsGivenUpOn", func(t *testing.T) {
		result := followMoveResult(derp.NotFound("test", "gone"), actorID)
		require.Equal(t, queue.ResultStatusFailure, result.Status)
	})

	t.Run("ABadRequestIsGivenUpOn", func(t *testing.T) {
		result := followMoveResult(derp.BadRequest("test", "not an address"), actorID)
		require.Equal(t, queue.ResultStatusFailure, result.Status)
	})

	t.Run("AServerThatIsDownIsRetried", func(t *testing.T) {
		result := followMoveResult(derp.Wrap(derp.Internal("test", "boom"), "test", "wrapped"), actorID)
		require.Equal(t, queue.ResultStatusError, result.Status)
		require.Error(t, result.Error)
	})

	t.Run("APlainErrorIsRetried", func(t *testing.T) {
		result := followMoveResult(errors.New("connection reset"), actorID)
		require.Equal(t, queue.ResultStatusError, result.Status)
	})

	t.Run("AThrottledServerIsWaitedOn", func(t *testing.T) {
		result := followMoveResult(derp.Wrap(throttled, "test", "wrapped"), actorID)
		require.Equal(t, queue.ResultStatusRequeue, result.Status)
		require.Equal(t, 30*time.Second, result.Delay)
	})
}
