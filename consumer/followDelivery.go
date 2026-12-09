package consumer

import (
	"context"
	"encoding/json"
	"strings"
	"time"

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

// followFinisher reports to the Following service that one send of a Follow has reached its end.  Production uses
// followDeliveryFinished, and a test swaps in a recorder, because ServerFactory only hands out a real service.Factory.
type followFinisher func(task queue.Task, followID string, token string) error

// followSettleAttempts and followSettleBackoff bound how hard a report is tried.  The report comes after the
// task has already been closed, so nothing would retry it later; a short backoff rides out a brief database blip.
// Past that, the held Undo still goes out at its ceiling (service.followUndoMaxHold).  The delay is a variable
// so a test does not have to wait.
const followSettleAttempts = 3

var followSettleBackoff = 250 * time.Millisecond

// settleFollow reports the end of the Follow that a send task carries, if it carries one.  Every other task
// returns at once.  Failing to report is logged and never changes the outcome of the task itself.
func (consumer Consumer) settleFollow(task queue.Task) {

	const location = "consumer.settleFollow"

	followID, token := followOfTask(task)

	if followID == "" {
		return
	}

	delay := followSettleBackoff

	for attempt := 1; ; attempt++ {

		err := consumer.finishFollow(task, followID, token)

		if err == nil {
			return
		}

		if attempt >= followSettleAttempts {
			derp.Report(derp.Wrap(err, location, "Unable to report the end of a Follow", followID))
			return
		}

		time.Sleep(delay)
		delay *= 2
	}
}

// followDeliveryFinished is the production followFinisher.  It runs after the task's own transaction has settled,
// on a plain session.
func followDeliveryFinished(serverFactory ServerFactory) followFinisher {

	return func(task queue.Task, followID string, token string) error {

		const location = "consumer.followDeliveryFinished"

		factory, err := serverFactory.ByHostname(getHostnameFromArgs(task.Arguments))

		if err != nil {
			return derp.Wrap(err, location, "Unrecognized hostname", followID)
		}

		session, err := factory.Server().Session(context.Background())

		if err != nil {
			return derp.Wrap(err, location, "Opening database session")
		}

		defer session.Close()

		return factory.Following().FollowDelivered(session, followID, token)
	}
}

// followOfTask returns the id of the Follow that a send task delivers, and the token of the send that carried it,
// or "" when the task delivers anything else.  A fan-out task carries the activity itself; a single-recipient task
// carries it as a serialized body.  The token is a task argument in both, never part of the activity that goes out.
// A delivery task queued before that (by the first release of tracking) still has it inside its body, so that is
// read as a fallback.  An Undo is not a Follow, even though it holds one.
func followOfTask(task queue.Task) (followID string, token string) {

	var activity mapof.Any

	switch task.Name {

	case sender.OutboxSendToAllRecipients:
		activity = task.Arguments

	case sender.OutboxSendToSingleRecipient:
		body := task.Arguments.GetString("body")

		// Most deliveries are not Follows, so skip parsing the ones that cannot name a Following
		if !strings.Contains(body, "/pub/following/") {
			return "", ""
		}

		if err := json.Unmarshal([]byte(body), &activity); err != nil {
			return "", ""
		}

	default:
		return "", ""
	}

	if activity.GetString(vocab.PropertyType) != vocab.ActivityTypeFollow {
		return "", ""
	}

	token = task.Arguments.GetString(service.FollowDeliveryTokenArgument)

	if token == "" {
		token = activity.GetString(service.FollowDeliveryTokenArgument)
	}

	return activity.GetString(vocab.PropertyID), token
}
