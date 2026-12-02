package consumer

import (
	"testing"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestVerifyFeatureAuthorization_Priority waits in storage: one fetch, never user-facing
func TestVerifyFeatureAuthorization_Priority(t *testing.T) {

	task := queue.NewTask(service.TaskVerifyFeatureAuthorization, mapof.Any{})
	task.Priority = -1

	require.NoError(t, PreProcessor(&task))

	// RULE: Assert the EXACT value.  A name that matches no case leaves Priority at the -1 sentinel.
	require.Equal(t, 64, task.Priority)
}

// TestVerifyFeatureAuthorization_RequiresArguments fails permanently, before touching the factory
func TestVerifyFeatureAuthorization_RequiresArguments(t *testing.T) {

	require.Equal(t, queue.Failure(nil).Status, VerifyFeatureAuthorization(nil, mapof.Any{}).Status)

	missing := mapof.Any{"userId": "5f9b3b9b9b9b9b9b9b9b9b9b", "requestId": "https://local.example/r"}
	require.Equal(t, queue.Failure(nil).Status, VerifyFeatureAuthorization(nil, missing).Status)
}
