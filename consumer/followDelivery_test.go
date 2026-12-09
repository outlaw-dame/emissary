package consumer

import (
	"encoding/json"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

// body serializes an activity the way hannibal's fan-out task does
func body(t *testing.T, activity mapof.Any) string {
	t.Helper()
	serialized, err := json.Marshal(activity)
	require.NoError(t, err)
	return string(serialized)
}

func TestFollowOfTask(t *testing.T) {

	const followID = "https://emissary.example/@64b7f0a1b2c3d4e5f6a7b8c9/pub/following/64b7f0a1b2c3d4e5f6a7b8ca"

	follow := mapof.Any{vocab.PropertyID: followID, vocab.PropertyType: vocab.ActivityTypeFollow, vocab.PropertyActor: "https://emissary.example/@x"}
	legacy := maps.Clone(follow)
	legacy[service.FollowDeliveryTokenArgument] = "tok"
	undo := mapof.Any{vocab.PropertyType: vocab.ActivityTypeUndo, vocab.PropertyObject: follow}
	like := mapof.Any{vocab.PropertyID: "https://emissary.example/like/1", vocab.PropertyType: vocab.ActivityTypeLike}

	cases := []struct {
		name     string
		task     queue.Task
		expected string
		token    string
	}{
		{name: "fan-out of a Follow", task: queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: legacy}, expected: followID, token: "tok"},
		{name: "delivery of a Follow", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, follow), service.FollowDeliveryTokenArgument: "tok"}}, expected: followID, token: "tok"},
		{name: "delivery of a Follow queued with the token in its body", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, legacy)}}, expected: followID, token: "tok"},
		{name: "delivery of a Follow with no token", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, follow)}}, expected: followID},
		{name: "delivery of an Undo holds a Follow but is not one", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, undo)}}, expected: ""},
		{name: "fan-out of an Undo", task: queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: undo}, expected: ""},
		{name: "delivery of something else", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, like)}}, expected: ""},
		{name: "body that is not JSON", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": "/pub/following/ {"}}, expected: ""},
		{name: "delivery with no body", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{}}, expected: ""},
		{name: "another task", task: queue.Task{Name: "Geocode", Arguments: follow}, expected: ""},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			id, token := followOfTask(test.task)
			require.Equal(t, test.expected, id)
			require.Equal(t, test.token, token)
		})
	}
}

// A Follow queued before tokens existed still names its Following, with an empty token
func TestFollowOfTask_NoToken(t *testing.T) {

	follow := mapof.Any{vocab.PropertyID: "https://emissary.example/@a/pub/following/b", vocab.PropertyType: vocab.ActivityTypeFollow}

	id, token := followOfTask(queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: follow})
	require.Equal(t, "https://emissary.example/@a/pub/following/b", id)
	require.Empty(t, token)
}

// finishRecorder stands in for the Following service and remembers every report it was given
type finishRecorder struct {
	calls  [][2]string
	failed int // how many of the first calls return an error
}

func (recorder *finishRecorder) finish(_ queue.Task, followID string, token string) error {
	recorder.calls = append(recorder.calls, [2]string{followID, token})
	if len(recorder.calls) <= recorder.failed {
		return errors.New("database down")
	}
	return nil
}

func followTasks(t *testing.T) (follow queue.Task, fanOut queue.Task, undo queue.Task, like queue.Task) {
	t.Helper()

	activity := mapof.Any{
		vocab.PropertyID:   "https://emissary.example/@64b7f0a1b2c3d4e5f6a7b8c9/pub/following/64b7f0a1b2c3d4e5f6a7b8ca",
		vocab.PropertyType: vocab.ActivityTypeFollow,
	}
	undoActivity := mapof.Any{vocab.PropertyType: vocab.ActivityTypeUndo, vocab.PropertyObject: activity}
	likeActivity := mapof.Any{vocab.PropertyID: "https://emissary.example/like/1", vocab.PropertyType: vocab.ActivityTypeLike}

	return queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, activity), service.FollowDeliveryTokenArgument: "tok"}},
		queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: mapof.Any{
			vocab.PropertyID:                    activity[vocab.PropertyID],
			vocab.PropertyType:                  vocab.ActivityTypeFollow,
			service.FollowDeliveryTokenArgument: "tok",
		}},
		queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, undoActivity)}},
		queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, likeActivity)}}
}

// TestConsumer_OnSuccess_NeverReportsAFollow is the first gap: the queue calls OnSuccess for a Requeue (an HTTP 429
// with the same Follow coming back later), and the hook cannot tell it from a Success.  So it must report nothing.
func TestConsumer_OnSuccess_NeverReportsAFollow(t *testing.T) {

	recorder := &finishRecorder{}
	consumer := New(nil)
	consumer.finishFollow = recorder.finish
	follow, fanOut, _, _ := followTasks(t)

	require.NoError(t, consumer.OnSuccess(follow))
	require.NoError(t, consumer.OnSuccess(fanOut))
	require.Empty(t, recorder.calls)
}

// TestConsumer_AfterSingleRecipient reports a Follow only for a real Success, never for a Requeue or a failed attempt
func TestConsumer_AfterSingleRecipient(t *testing.T) {

	follow, _, undo, like := followTasks(t)

	cases := []struct {
		name     string
		task     queue.Task
		result   queue.Result
		reported bool
	}{
		{name: "Follow succeeded", task: follow, result: queue.Success(), reported: true},
		{name: "Follow requeued (HTTP 429)", task: follow, result: queue.Requeue(time.Minute), reported: false},
		{name: "Follow will be retried", task: follow, result: queue.Error(errors.New("down")), reported: false},
		{name: "Follow failed for good", task: follow, result: queue.Failure(errors.New("rejected")), reported: false},
		{name: "Follow ignored", task: follow, result: queue.Ignored(), reported: false},
		{name: "Undo succeeded", task: undo, result: queue.Success(), reported: false},
		{name: "Like succeeded", task: like, result: queue.Success(), reported: false},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {

			recorder := &finishRecorder{}
			consumer := New(nil)
			consumer.finishFollow = recorder.finish

			// The result passes through untouched
			require.Equal(t, test.result, consumer.afterSingleRecipient(test.task, test.result))

			if test.reported {
				require.Equal(t, [][2]string{{"https://emissary.example/@64b7f0a1b2c3d4e5f6a7b8c9/pub/following/64b7f0a1b2c3d4e5f6a7b8ca", "tok"}}, recorder.calls)
			} else {
				require.Empty(t, recorder.calls)
			}
		})
	}
}

// TestConsumer_Run_FollowThatCannotBeSentIsNotReported drives the real Run: with no domain to send from, the
// attempt is not a Success, so nothing may be reported
func TestConsumer_Run_FollowThatCannotBeSentIsNotReported(t *testing.T) {

	recorder := &finishRecorder{}
	consumer := New(unresolvableFactory{})
	consumer.finishFollow = recorder.finish
	follow, _, _, _ := followTasks(t)
	follow.Arguments["actor"] = "https://emissary.example/@x"

	result := consumer.Run(follow)

	require.NotEqual(t, queue.ResultStatusSuccess, result.Status)
	require.Empty(t, recorder.calls)
}

// TestConsumer_OnFailure reports an abandoned Follow, fan-out or delivery, and nothing else
func TestConsumer_OnFailure(t *testing.T) {

	follow, fanOut, undo, like := followTasks(t)
	failure := errors.New("gave up")

	for name, task := range map[string]queue.Task{"delivery": follow, "fan-out": fanOut} {
		recorder := &finishRecorder{}
		consumer := New(nil)
		consumer.finishFollow = recorder.finish

		require.NoError(t, consumer.OnFailure(task, failure), name)
		require.Len(t, recorder.calls, 1, name)
		require.Equal(t, "tok", recorder.calls[0][1], name)
	}

	for name, task := range map[string]queue.Task{"undo": undo, "like": like, "other": {Name: "Geocode", Arguments: mapof.Any{}}} {
		recorder := &finishRecorder{}
		consumer := New(nil)
		consumer.finishFollow = recorder.finish

		require.NoError(t, consumer.OnFailure(task, failure), name)
		require.Empty(t, recorder.calls, name)
	}
}

// TestConsumer_SettleFollow_RetriesABriefOutage makes sure one hiccup of the database does not leave an Undo held
// for hours, and that a lasting outage gives up after a bounded number of tries
func TestConsumer_SettleFollow_RetriesABriefOutage(t *testing.T) {

	previous := followSettleBackoff
	followSettleBackoff = time.Millisecond
	t.Cleanup(func() { followSettleBackoff = previous })

	follow, _, _, _ := followTasks(t)

	recorder := &finishRecorder{failed: 2}
	consumer := New(nil)
	consumer.finishFollow = recorder.finish
	consumer.settleFollow(follow)
	require.Len(t, recorder.calls, 3, "two failures, then the report goes through")

	recorder = &finishRecorder{failed: 100}
	consumer.finishFollow = recorder.finish
	consumer.settleFollow(follow)
	require.Len(t, recorder.calls, followSettleAttempts)
}
