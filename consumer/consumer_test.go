package consumer

import (
	"errors"
	"testing"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// TestConsumer_IgnoresUnknownTasks confirms that a task Emissary does not own is passed back to
// the queue.  The nil ServerFactory is the proof: a task that was recognized would reach for it.
func TestConsumer_IgnoresUnknownTasks(t *testing.T) {

	consumer := New(nil)

	for _, name := range []string{"", "NotATask", "geocode", "Geocode-Extra"} {
		result := consumer.Run(queue.Task{Name: name, Arguments: mapof.NewAny()})
		require.Equal(t, queue.ResultStatusIgnored, result.Status, "task %q", name)
	}
}

// TestConsumer_LifecycleHooksAreSilent pins the DEFAULT of the four lifecycle hooks.  They run for
// every task in the system, and only SyncStreamSource acts on them today -- see
// syncStreamSource_test.go.  The nil ServerFactory is the proof: a hook that dispatched would
// reach for it.
func TestConsumer_LifecycleHooksAreSilent(t *testing.T) {

	consumer := New(nil)
	task := queue.Task{Name: "Geocode", Arguments: mapof.NewAny(), RetryCount: 3, RetryMax: 8}
	failure := errors.New("something went wrong")

	require.NoError(t, consumer.OnPublish(&task))
	require.NoError(t, consumer.OnSuccess(task))
	require.NoError(t, consumer.OnError(task, failure))
	require.NoError(t, consumer.OnFailure(task, failure))
}

// A fan-out task that carries the delivery token must go to the token-stripping handler.  The plain
// handler would serialize the whole argument map, token included, as the body sent to remote servers.
func TestConsumer_RoutesTokenFanOut(t *testing.T) {

	var ran []string
	spy := func(name string) fanOutHandler {
		return func(ServerFactory, mapof.Any) queue.Result {
			ran = append(ran, name)
			return queue.Success()
		}
	}

	consumer := Consumer{fanOut: spy("plain"), fanOutWithToken: spy("token")}

	run := func(args mapof.Any) []string {
		ran = nil
		result := consumer.Run(queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: args})
		require.Equal(t, queue.ResultStatusSuccess, result.Status)
		return ran
	}

	require.Equal(t, []string{"token"}, run(mapof.Any{service.FollowDeliveryTokenArgument: "tok"}))
	require.Equal(t, []string{"plain"}, run(mapof.Any{"type": "Follow"}))
	require.Equal(t, []string{"plain"}, run(mapof.Any{service.FollowDeliveryTokenArgument: ""}))
}
