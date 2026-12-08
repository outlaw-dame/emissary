package consumer

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
)

// UndoFollow is one look of a held Undo at its Follow (service.Following.RunUndoFollow)
func UndoFollow(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {
	return factory.Following().RunUndoFollow(session, args)
}

// followDeliveryFinished tells the Following service that a Follow we sent has reached its end: the remote
// server took it (a delivered single-recipient task), or the queue gave up on it (a failed one).  Only a task
// whose own activity is a Follow counts; every other delivery returns at once.  It runs after the task's own
// transaction has settled, on a plain session.
func followDeliveryFinished(serverFactory ServerFactory, task queue.Task) error {

	const location = "consumer.followDeliveryFinished"

	followID := followIDOfTask(task)

	if followID == "" {
		return nil
	}

	factory, err := serverFactory.ByHostname(getHostnameFromArgs(task.Arguments))

	if err != nil {
		return derp.Wrap(err, location, "Unrecognized hostname", followID)
	}

	session, err := factory.Server().Session(context.Background())

	if err != nil {
		return derp.Wrap(err, location, "Opening database session")
	}

	defer session.Close()

	return factory.Following().FollowDelivered(session, followID)
}

// followIDOfTask returns the id of the Follow that a send task delivers, or "" when the task delivers anything else.
// A fan-out task carries the activity itself; a single-recipient task carries it as a serialized body.  An
// Undo is not a Follow, even though it holds one.
func followIDOfTask(task queue.Task) string {

	var activity mapof.Any

	switch task.Name {

	case sender.OutboxSendToAllRecipients:
		activity = task.Arguments

	case sender.OutboxSendToSingleRecipient:
		body := task.Arguments.GetString("body")

		// Most deliveries are not Follows, so skip parsing the ones that cannot name a Following
		if !strings.Contains(body, "/pub/following/") {
			return ""
		}

		if err := json.Unmarshal([]byte(body), &activity); err != nil {
			return ""
		}

	default:
		return ""
	}

	if activity.GetString(vocab.PropertyType) != vocab.ActivityTypeFollow {
		return ""
	}

	return activity.GetString(vocab.PropertyID)
}
