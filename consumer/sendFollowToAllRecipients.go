package consumer

import (
	"encoding/json"
	"maps"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
)

// SendFollowToAllRecipients is the fan-out for a Follow that carries a delivery token (service.Following.sendFollow).
// It does what hannibal's fan-out does, except that the token is kept out of the activity: the token goes onto each
// delivery task as an argument of its own, which only this server ever reads, and the body that is signed and
// posted to the remote inbox never contains it.
func SendFollowToAllRecipients(factory *service.Factory, session data.Session, args mapof.Any) queue.Result {

	locator := factory.SendLocator(session).BoundToSender(args.GetString(vocab.PropertyActor))
	return fanOutFollow(locator, factory.Queue().Publish, args)
}

// fanOutFollow queues one delivery task per inbox addressed by the Follow in args
func fanOutFollow(locator sender.Locator, publish func(queue.Task) error, args mapof.Any) queue.Result {

	const location = "consumer.fanOutFollow"

	actorID := args.GetString(vocab.PropertyActor)
	actor, err := locator.Actor(actorID)

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Unable to locate actor", actorID))
	}

	// Resolve each addressee into an inbox, once
	var inboxes []string
	seen := map[string]struct{}{}

	for _, property := range []string{vocab.PropertyTo, vocab.PropertyCC, vocab.PropertyBTo, vocab.PropertyBCC} {
		for _, addressee := range args.GetSliceOfString(property) {

			recipients, err := locator.Recipient(addressee)

			if err != nil {
				return queue.Error(derp.Wrap(err, location, "Unable to resolve recipient", addressee))
			}

			for inbox := range recipients {
				if _, duplicate := seen[inbox]; duplicate || inbox == "" {
					continue
				}
				seen[inbox] = struct{}{}
				inboxes = append(inboxes, inbox)
			}
		}
	}

	// The wire format is the activity without the token (and, like hannibal, without its blind addressing)
	token := args.GetString(service.FollowDeliveryTokenArgument)
	activity := maps.Clone(args)
	delete(activity, service.FollowDeliveryTokenArgument)
	delete(activity, vocab.PropertyBCC)
	delete(activity, vocab.PropertyBTo)

	serialized, err := json.Marshal(activity)

	if err != nil {
		return queue.Failure(derp.Wrap(err, location, "Unable to serialize outbound activity"))
	}

	for _, inbox := range inboxes {

		task := queue.NewTask(sender.OutboxSendToSingleRecipient, mapof.Any{
			"actor": actor.ActorID(),
			"inbox": inbox,
			"body":  string(serialized),

			// Stays on this server: SendToSingleRecipient reads only the arguments above
			service.FollowDeliveryTokenArgument: token,
		})

		if err := publish(task); err != nil {
			return queue.Error(derp.Wrap(err, location, "Unable to enqueue outbound activity", inbox))
		}
	}

	return queue.Success()
}
