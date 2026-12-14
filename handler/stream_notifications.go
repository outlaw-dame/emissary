package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"sync"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/durablestream"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetNotificationStream serves the signed-in User's NotificationLog as a Durable Stream
// (tools/durablestream): catch-up reads, long-poll, and SSE, each resumable from an offset.
// Unlike /@me/sse/notifications, a browser that slept or lost its connection gets every
// entry it missed, and an entry written on any server reaches a reader on any other.
func GetNotificationStream(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.GetNotificationStream"

	log := notificationLogReader{service: factory.Notification(), session: session, userID: user.UserID}
	waker := brokerWaker{broker: factory.RealtimeBroker(), request: ctx.Request(), objectID: user.UserID, topic: realtime.TopicNotificationLog}

	// ctx.Response() (not its Writer) so echo knows the response is committed, and can flush SSE events
	if err := serveLiveStream(ctx.Response(), ctx.Request(), streamReaders, "notifications", user.UserID, log, waker); err != nil {
		return derp.Wrap(err, location, "Serving notification stream", user.UserID)
	}

	return nil
}

// notificationLogReader reads one User's NotificationLog for durablestream
type notificationLogReader struct {
	service *service.Notification
	session data.Session
	userID  primitive.ObjectID
}

// notificationLogMessage is the JSON a browser receives for each entry
type notificationLogMessage struct {
	Sequence       int64  `json:"seq"`
	NotificationID string `json:"notificationId,omitempty"`
	Type           string `json:"type,omitempty"`
	CreateDate     int64  `json:"createDate"`
}

// Read implements durablestream.Log. MongoDB returns only the entries numbered above `after`, so a live
// reader that re-reads on every wake-up and every poll interval moves a page, not the whole retained log.
func (reader notificationLogReader) Read(ctx context.Context, after uint64, limit int) (durablestream.Batch, error) {

	const location = "handler.notificationLogReader.Read"

	page, err := reader.service.LoadLogAfter(ctx, reader.session, reader.userID, logOffset(after), limit)

	if err != nil {
		return durablestream.Batch{}, derp.Wrap(err, location, "Loading notification log", reader.userID)
	}

	return notificationLogBatch(page, after, limit), nil
}

// notificationLogBatch turns a loaded page into the batch a reader at `after` should receive. The page is
// already filtered in the database; this filters again so the batch is right for any page it is given.
func notificationLogBatch(page model.NotificationLogPage, after uint64, limit int) durablestream.Batch {

	result := durablestream.Batch{}

	if page.Sequence > 0 {
		result.Tail = uint64(page.Sequence)
	}

	if page.Earliest > 0 {
		result.Earliest = uint64(page.Earliest)
	}

	for _, entry := range page.Entries {

		if len(result.Messages) >= limit {
			break
		}

		if entry.Sequence <= 0 || uint64(entry.Sequence) <= after {
			continue
		}

		message := notificationLogMessage{
			Sequence:   entry.Sequence,
			Type:       entry.Type,
			CreateDate: entry.CreateDate,
		}

		// A bulk change (mark all read, a delete) names no single notification
		if !entry.NotificationID.IsZero() {
			message.NotificationID = entry.NotificationID.Hex()
		}

		encoded, err := json.Marshal(message)

		if err != nil {
			continue // a struct of strings and ints always marshals; this is only defensive
		}

		result.Messages = append(result.Messages, durablestream.Message{
			Sequence: uint64(entry.Sequence),
			Data:     encoded,
		})
	}

	return result
}

// brokerWaker wakes a waiting read whenever this server's broker receives a message on `topic` for `objectID`:
// a User's NotificationLog, or an Identity's AccessLog. Every server's change watcher (queries.WatchNotificationLog,
// queries.WatchAccessLog) sends one for every append, wherever it was written.
type brokerWaker struct {
	broker   *realtime.Broker
	request  *http.Request
	objectID primitive.ObjectID
	topic    int
}

// Subscribe implements durablestream.Waker
func (waker brokerWaker) Subscribe(ctx context.Context) (<-chan struct{}, func()) {

	client := realtime.NewClient(waker.request, waker.objectID, waker.topic)

	wake := make(chan struct{}, 1)

	// A closed broker or an ended request leaves the reader with no wake-ups, so it falls back
	// to re-reading the log on its own timer
	if !waker.broker.Subscribe(ctx, client) {
		return wake, func() {}
	}

	done := make(chan struct{})

	// Turn broker messages into wake-ups. Several messages before the reader looks collapse into one.
	go func() {
		for {
			select {

			case <-ctx.Done():
				return

			case <-done:
				return

			case <-client.WriteChannel:
				select {
				case wake <- struct{}{}:
				default:
				}
			}
		}
	}()

	var once sync.Once

	return wake, func() {
		once.Do(func() {
			close(done)
			waker.broker.Unsubscribe(client)
		})
	}
}
