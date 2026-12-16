package realtime

import (
	"context"
	"sync"
	"testing"
	"time"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestBroker_ConcurrentAccess hammers the broker with concurrent connects,
// disconnects, and deliveries for the same object.  Its purpose is to be run
// under the race detector (`go test -race`): notifySSE reads the client maps
// from its own goroutine while listen() mutates them on connect/disconnect, so
// without the broker's mutex this is a data race.
func TestBroker_ConcurrentAccess(t *testing.T) {

	updateChannel := make(chan Message, 256)
	broker := NewBroker(updateChannel)
	defer broker.Close()

	userID := primitive.NewObjectID()

	var waitGroup sync.WaitGroup

	// Publisher: fire a stream of notification messages for userID, each of which
	// spawns a notifySSE goroutine that reads the client map.
	waitGroup.Add(1)
	go func() {
		defer waitGroup.Done()
		for index := 0; index < 500; index++ {
			updateChannel <- NewMessage_Notification(userID)
		}
	}()

	// Churn: several workers connect and immediately disconnect clients watching
	// userID, mutating the maps while the publisher's notifySSE goroutines read them.
	for worker := 0; worker < 8; worker++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			for index := 0; index < 200; index++ {
				client := NewClient(nil, userID, TopicNotification)
				broker.AddClient <- client
				broker.RemoveClient <- client
			}
		}()
	}

	waitGroup.Wait()

	// Let any in-flight notifySSE goroutines finish touching the maps before the
	// deferred Close() stops the broker.
	time.Sleep(50 * time.Millisecond)
}

// TestBroker_Delivery confirms a connected client on a matching topic actually
// receives a published message.  AddClient is sent first on an unbuffered channel,
// so listen() finishes registering the client before it can dequeue the message
// that spawns notifySSE — making the delivery deterministic.
func TestBroker_Delivery(t *testing.T) {

	updateChannel := make(chan Message)
	broker := NewBroker(updateChannel)
	defer broker.Close()

	userID := primitive.NewObjectID()
	client := NewClient(nil, userID, TopicNotification)

	broker.AddClient <- client
	updateChannel <- NewMessage_Notification(userID)

	select {
	case message := <-client.WriteChannel:
		if message.Topic != TopicNotification {
			t.Fatalf("expected TopicNotification (%d), got %d", TopicNotification, message.Topic)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for SSE delivery")
	}
}

// TestBroker_Send confirms the direct-delivery entry point: Send delivers
// synchronously on the caller's goroutine, so a registered client's buffered
// WriteChannel holds the message as soon as Send returns.
func TestBroker_Send(t *testing.T) {

	broker := NewBroker(make(chan Message))
	defer broker.Close()

	userID := primitive.NewObjectID()
	client := NewClient(nil, userID, TopicNotification)

	// AddClient is unbuffered, but listen() registers the client after receiving it,
	// so wait for the loop to come back around before sending.
	broker.AddClient <- client
	settle(t, broker)

	broker.Send(NewMessage_Notification(userID))

	// Send delivers on this goroutine, so the buffer is already filled and a single
	// non-blocking read is deterministic.
	select {
	case message := <-client.WriteChannel:
		if message.Topic != TopicNotification {
			t.Fatalf("expected TopicNotification (%d), got %d", TopicNotification, message.Topic)
		}
	default:
		t.Fatal("Send returned without delivering to the client's buffer")
	}
}

// TestBroker_TopicFilter confirms a client only receives messages for its own
// topic (or TopicAll), never an unrelated one.
func TestBroker_TopicFilter(t *testing.T) {

	updateChannel := make(chan Message)
	broker := NewBroker(updateChannel)
	defer broker.Close()

	userID := primitive.NewObjectID()

	// This client watches inbox activity, NOT notifications.
	client := NewClient(nil, userID, TopicInboxActivity)

	broker.AddClient <- client
	updateChannel <- NewMessage_Notification(userID) // wrong topic for this client

	select {
	case message := <-client.WriteChannel:
		t.Fatalf("client received a message for a topic it does not watch: %+v", message)
	case <-time.After(100 * time.Millisecond):
		// Success: nothing delivered.
	}
}

// TestBroker_SubscribeAndUnsubscribe confirms a subscribed client receives messages and that
// Unsubscribe stops delivery.
func TestBroker_SubscribeAndUnsubscribe(t *testing.T) {

	broker := NewBroker(make(chan Message))
	defer broker.Close()

	userID := primitive.NewObjectID()
	client := NewClient(nil, userID, TopicNotification)

	if !broker.Subscribe(context.Background(), client) {
		t.Fatal("Subscribe refused a client on an open broker")
	}

	// Subscribe returns when the loop has received the client, not when it has registered it
	settle(t, broker)

	broker.Send(NewMessage_Notification(userID))

	select {
	case <-client.WriteChannel:
	case <-time.After(2 * time.Second):
		t.Fatal("subscribed client did not receive the message")
	}

	broker.Unsubscribe(client)

	// Unsubscribe returns once the loop has taken the client, before it has removed it
	broker.Unsubscribe(client)
	settle(t, broker)

	broker.Send(NewMessage_Notification(userID))

	select {
	case <-client.WriteChannel:
		t.Fatal("unsubscribed client still received messages")
	default:
	}
}

// settle returns once the broker's loop has finished every add/remove handed to it so far.
// The loop handles one request at a time, so receiving a further request proves the previous
// one (registration or removal, which happens after the channel receive) is complete.
func settle(t *testing.T, broker *Broker) {
	t.Helper()

	barrier := NewClient(nil, primitive.NewObjectID(), TopicAll)

	select {
	case broker.AddClient <- barrier:
	case <-time.After(2 * time.Second):
		t.Fatal("broker loop did not accept a request")
	}
}

// returnsWithin runs fn and reports whether it returned before the timeout
func returnsWithin(timeout time.Duration, fn func()) bool {

	done := make(chan struct{})

	go func() {
		defer close(done)
		fn()
	}()

	select {
	case <-done:
		return true
	case <-time.After(timeout):
		return false
	}
}

// TestBroker_SubscribeAfterClose confirms attaching to a closed broker returns false instead of
// blocking forever on the unbuffered AddClient channel (which leaks the caller's goroutine).
func TestBroker_SubscribeAfterClose(t *testing.T) {

	broker := NewBroker(make(chan Message))
	broker.Close()
	broker.Close() // closing twice is harmless

	var subscribed bool

	finished := returnsWithin(2*time.Second, func() {
		subscribed = broker.Subscribe(context.Background(), NewClient(nil, primitive.NewObjectID(), TopicAll))
	})

	if !finished {
		t.Fatal("Subscribe blocked on a closed broker")
	}

	if subscribed {
		t.Fatal("Subscribe reported success on a closed broker")
	}

	select {
	case <-broker.Done():
	default:
		t.Fatal("Done is not closed after Close")
	}
}

// TestBroker_UnsubscribeAfterClose confirms detaching from a closed broker does not block.
func TestBroker_UnsubscribeAfterClose(t *testing.T) {

	broker := NewBroker(make(chan Message))
	client := NewClient(nil, primitive.NewObjectID(), TopicAll)

	if !broker.Subscribe(context.Background(), client) {
		t.Fatal("Subscribe failed on an open broker")
	}

	broker.Close()

	if !returnsWithin(2*time.Second, func() { broker.Unsubscribe(client) }) {
		t.Fatal("Unsubscribe blocked on a closed broker")
	}
}

// TestBroker_SubscribeStopsWhenContextEnds confirms a caller waiting to attach can give up.
func TestBroker_SubscribeStopsWhenContextEnds(t *testing.T) {

	// A broker whose loop is not running, so nothing ever receives from AddClient
	broker := &Broker{AddClient: make(chan *Client), RemoveClient: make(chan *Client), closed: make(chan struct{})}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var subscribed bool

	if !returnsWithin(2*time.Second, func() {
		subscribed = broker.Subscribe(ctx, NewClient(nil, primitive.NewObjectID(), TopicAll))
	}) {
		t.Fatal("Subscribe ignored a cancelled context")
	}

	if subscribed {
		t.Fatal("Subscribe reported success after its context ended")
	}
}
