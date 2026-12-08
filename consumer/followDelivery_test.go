package consumer

import (
	"encoding/json"
	"testing"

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

func TestFollowIDOfTask(t *testing.T) {

	const followID = "https://emissary.example/@64b7f0a1b2c3d4e5f6a7b8c9/pub/following/64b7f0a1b2c3d4e5f6a7b8ca"

	follow := mapof.Any{vocab.PropertyID: followID, vocab.PropertyType: vocab.ActivityTypeFollow, vocab.PropertyActor: "https://emissary.example/@x"}
	undo := mapof.Any{vocab.PropertyType: vocab.ActivityTypeUndo, vocab.PropertyObject: follow}
	like := mapof.Any{vocab.PropertyID: "https://emissary.example/like/1", vocab.PropertyType: vocab.ActivityTypeLike}

	cases := []struct {
		name     string
		task     queue.Task
		expected string
	}{
		{name: "fan-out of a Follow", task: queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: follow}, expected: followID},
		{name: "delivery of a Follow", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, follow)}}, expected: followID},
		{name: "delivery of an Undo holds a Follow but is not one", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, undo)}}, expected: ""},
		{name: "fan-out of an Undo", task: queue.Task{Name: sender.OutboxSendToAllRecipients, Arguments: undo}, expected: ""},
		{name: "delivery of something else", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": body(t, like)}}, expected: ""},
		{name: "body that is not JSON", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{"body": "/pub/following/ {"}}, expected: ""},
		{name: "delivery with no body", task: queue.Task{Name: sender.OutboxSendToSingleRecipient, Arguments: mapof.Any{}}, expected: ""},
		{name: "another task", task: queue.Task{Name: "Geocode", Arguments: follow}, expected: ""},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			require.Equal(t, test.expected, followIDOfTask(test.task))
		})
	}
}
