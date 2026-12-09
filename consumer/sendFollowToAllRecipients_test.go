package consumer

import (
	"crypto"
	"encoding/json"
	"errors"
	"iter"
	"slices"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
)

type testActor struct{}

func (testActor) ActorID() string { return "https://emissary.example/@me" }
func (testActor) PrivateKey() (string, crypto.PrivateKey) {
	return "https://emissary.example/@me#main-key", nil
}

// testLocator resolves each addressee to the inbox registered for it
type testLocator struct {
	inboxes  map[string][]string
	actorErr error
}

func (locator testLocator) Actor(string) (sender.Actor, error) {
	if locator.actorErr != nil {
		return nil, locator.actorErr
	}
	return testActor{}, nil
}

func (locator testLocator) Recipient(url string) (iter.Seq[string], error) {
	inboxes, ok := locator.inboxes[url]
	if !ok {
		return nil, errors.New("unknown recipient")
	}
	return slices.Values(inboxes), nil
}

func trackedFollow() mapof.Any {
	return mapof.Any{
		vocab.PropertyID:                    "https://emissary.example/@64b7f0a1b2c3d4e5f6a7b8c9/pub/following/64b7f0a1b2c3d4e5f6a7b8ca",
		vocab.PropertyType:                  vocab.ActivityTypeFollow,
		vocab.PropertyActor:                 "https://emissary.example/@me",
		vocab.PropertyObject:                "https://remote.example/@you",
		vocab.PropertyTo:                    []string{"https://remote.example/@you"},
		service.FollowDeliveryTokenArgument: "tok",
	}
}

// The token is on the task and not in the body that is signed and posted to the remote server
func TestFanOutFollow_TokenStaysLocal(t *testing.T) {

	locator := testLocator{inboxes: map[string][]string{"https://remote.example/@you": {"https://remote.example/inbox", "https://remote.example/inbox"}}}
	var published []queue.Task

	result := fanOutFollow(locator, func(task queue.Task) error {
		published = append(published, task)
		return nil
	}, trackedFollow())

	require.Equal(t, queue.ResultStatusSuccess, result.Status)
	require.Len(t, published, 1, "an inbox is delivered to once")

	task := published[0]
	require.Equal(t, sender.OutboxSendToSingleRecipient, task.Name)
	require.Equal(t, "https://remote.example/inbox", task.Arguments.GetString("inbox"))
	require.Equal(t, "tok", task.Arguments.GetString(service.FollowDeliveryTokenArgument))

	body := task.Arguments.GetString("body")
	require.NotContains(t, body, service.FollowDeliveryTokenArgument)
	require.NotContains(t, body, "tok")

	var wire mapof.Any
	require.NoError(t, json.Unmarshal([]byte(body), &wire))
	require.Equal(t, vocab.ActivityTypeFollow, wire.GetString(vocab.PropertyType))
	require.Equal(t, "https://remote.example/@you", wire.GetString(vocab.PropertyObject))

	// The report still finds the Follow and the token
	followID, token := followOfTask(task)
	require.Equal(t, trackedFollow().GetString(vocab.PropertyID), followID)
	require.Equal(t, "tok", token)
}

// The caller's activity is not changed, and blind addressing is dropped like hannibal does
func TestFanOutFollow_LeavesArgumentsAndDropsBlindAddressing(t *testing.T) {

	locator := testLocator{inboxes: map[string][]string{"a": {"https://a.example/inbox"}, "b": {"https://b.example/inbox"}, "c": {"https://c.example/inbox"}}}
	args := trackedFollow()
	args[vocab.PropertyTo] = []string{"a"}
	args[vocab.PropertyBCC] = []string{"b"}
	args[vocab.PropertyBTo] = []string{"c"}

	var published []queue.Task
	result := fanOutFollow(locator, func(task queue.Task) error {
		published = append(published, task)
		return nil
	}, args)

	require.Equal(t, queue.ResultStatusSuccess, result.Status)
	require.Len(t, published, 3, "blind recipients are still delivered to")
	require.Equal(t, "tok", args.GetString(service.FollowDeliveryTokenArgument), "the task's own arguments keep the token")

	for _, task := range published {
		body := task.Arguments.GetString("body")
		require.False(t, strings.Contains(body, "bcc"))
		require.False(t, strings.Contains(body, "bto"))

		var wire mapof.Any
		require.NoError(t, json.Unmarshal([]byte(body), &wire))
		require.NotContains(t, wire, vocab.PropertyBCC)
		require.NotContains(t, wire, vocab.PropertyBTo)
	}
}

// An addressee that resolves to an empty inbox gets no task
func TestFanOutFollow_SkipsEmptyInbox(t *testing.T) {

	locator := testLocator{inboxes: map[string][]string{"https://remote.example/@you": {"", "https://remote.example/inbox", ""}}}
	var published []queue.Task

	result := fanOutFollow(locator, func(task queue.Task) error {
		published = append(published, task)
		return nil
	}, trackedFollow())

	require.Equal(t, queue.ResultStatusSuccess, result.Status)
	require.Len(t, published, 1)
	require.Equal(t, "https://remote.example/inbox", published[0].Arguments.GetString("inbox"))
}

func TestFanOutFollow_Errors(t *testing.T) {

	noop := func(queue.Task) error { return nil }

	t.Run("unknown actor fails for good", func(t *testing.T) {
		result := fanOutFollow(testLocator{actorErr: errors.New("no such actor")}, noop, trackedFollow())
		require.Equal(t, queue.ResultStatusFailure, result.Status)
	})

	t.Run("recipient that cannot be resolved is retried", func(t *testing.T) {
		result := fanOutFollow(testLocator{}, noop, trackedFollow())
		require.Equal(t, queue.ResultStatusError, result.Status)
	})

	t.Run("publish failure is retried", func(t *testing.T) {
		locator := testLocator{inboxes: map[string][]string{"https://remote.example/@you": {"https://remote.example/inbox"}}}
		result := fanOutFollow(locator, func(queue.Task) error { return errors.New("queue down") }, trackedFollow())
		require.Equal(t, queue.ResultStatusError, result.Status)
	})
}
