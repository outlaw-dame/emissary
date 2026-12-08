package service

import (
	"net/url"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// relayResendInterval is how long, in seconds, a Follow to a relay waits for its Accept before the
// sweep sends it again.  buzzrelay sends its one Accept within five seconds or never.
const relayResendInterval = int64(60 * 60)

// relayResendWindow is how long, in seconds, re-sends of one unaccepted Follow continue.  After
// that the next sync starts a fresh Follow cycle, with a new id; the sweep queues that sync, so a
// relay that dropped every Follow is still asked again, about once an hour, while anyone wants it.
const relayResendWindow = followResendWindow

// relayUndoResendInterval is how long, in seconds, an Undo waits before an Announce through the
// subscription it ended sends it again.  An Undo can be lost as easily as an Accept, and a relay
// that never received it keeps delivering forever; one more Undo a day is cheap.
const relayUndoResendInterval = int64(24 * 60 * 60)

// RelaySubscription manages the domain's own follows of relay actors (buzzrelay's /tag/{tag}, and
// later /instance/{host}).  They are sent by the domain's @application actor, so they are shared by
// every local User and appear in nobody's following list.  See AGENTS.md for the design and the
// buzzrelay traps it works around.
type RelaySubscription struct {
	outboxService    *Outbox
	tagFollowService *TagFollow
	queue            *queue.Queue
	host             string
	hostname         string
	actorID          string                                     // The @application actor that follows relays
	relayHost        func() string                              // The relay this domain subscribes through, or ""
	loadDocument     func(url string) (streams.Document, error) // Loads a document as the @application actor
}

// NewRelaySubscription returns a fully initialized RelaySubscription service
func NewRelaySubscription() RelaySubscription {
	return RelaySubscription{}
}

/******************************************
 * Lifecycle Methods
 ******************************************/

// Refresh updates any stateful data that is cached inside this service.
func (service *RelaySubscription) Refresh(factory *Factory) {
	service.outboxService = factory.Outbox()
	service.tagFollowService = factory.TagFollow()
	service.queue = factory.Queue()
	service.host = factory.Host()
	service.hostname = factory.Hostname()
	service.actorID = factory.Domain().ActorID()

	domainService := factory.Domain()
	activityService := factory.ActivityStream()

	service.relayHost = func() string {
		return domainService.Cached().TagRelayHost()
	}

	service.loadDocument = func(url string) (streams.Document, error) {
		return activityService.AppClient().Load(url)
	}
}

// Close stops any background processes controlled by this service
func (service *RelaySubscription) Close() {
	// Nothing to do here.
}

/******************************************
 * Common Data Methods
 ******************************************/

// collection returns the RelaySubscription collection for the provided database session
func (service *RelaySubscription) collection(session data.Session) data.Collection {
	return session.Collection("RelaySubscription")
}

// Query returns the RelaySubscriptions that match the provided criteria
func (service *RelaySubscription) Query(session data.Session, criteria exp.Expression, options ...option.Option) ([]model.RelaySubscription, error) {
	result := make([]model.RelaySubscription, 0)
	err := service.collection(session).Query(&result, notDeleted(criteria), options...)
	return result, err
}

// Load retrieves a RelaySubscription from the database
func (service *RelaySubscription) Load(session data.Session, criteria exp.Expression, subscription *model.RelaySubscription) error {

	if err := service.collection(session).Load(notDeleted(criteria), subscription); err != nil {
		return derp.Wrap(err, "service.RelaySubscription.Load", "Loading RelaySubscription", criteria)
	}

	return nil
}

// Save adds/updates a RelaySubscription in the database
func (service *RelaySubscription) Save(session data.Session, subscription *model.RelaySubscription, note string) error {

	const location = "service.RelaySubscription.Save"

	if _, err := service.Schema().Validate(subscription); err != nil {
		return derp.Wrap(err, location, "Validating RelaySubscription", subscription.RelaySubscriptionID)
	}

	if err := service.collection(session).Save(subscription, note); err != nil {
		return derp.Wrap(err, location, "Saving RelaySubscription", subscription.RelaySubscriptionID)
	}

	return nil
}

// Schema returns the rosetta schema that describes a RelaySubscription
func (service *RelaySubscription) Schema() schema.Schema {
	return schema.New(model.RelaySubscriptionSchema())
}

// LoadByKey loads the subscription for one relay actor
func (service *RelaySubscription) LoadByKey(session data.Session, relayHost string, kind string, value string, subscription *model.RelaySubscription) error {
	criteria := exp.Equal("relayHost", relayHost).AndEqual("kind", kind).AndEqual("value", value)
	return service.Load(session, criteria, subscription)
}

// QueryByRelayActorID returns every subscription to one relay actor.  There is usually one, but two
// tag values can name the same buzzrelay actor, because buzzrelay transliterates and we do not.
func (service *RelaySubscription) QueryByRelayActorID(session data.Session, relayActorID string) ([]model.RelaySubscription, error) {
	return service.Query(session, exp.Equal("relayActorId", relayActorID))
}

/******************************************
 * Relay Addresses
 ******************************************/

// RelayActorURL returns the address of a relay actor, before the relay names its canonical id
func RelayActorURL(relayHost string, kind string, value string) string {

	path := "/tag/"

	if kind == model.RelaySubscriptionKindInstance {
		path = "/instance/"
	}

	return uri.GuessProtocolForHostname(relayHost) + relayHost + path + url.PathEscape(value)
}

// followActivityID returns a new, unique id for a Follow of a relay actor.  Each Follow cycle gets its
// own, so a late Accept of an older, Undone Follow can never activate the subscription again.
func (service *RelaySubscription) followActivityID(subscription *model.RelaySubscription) string {
	return service.actorID + "/relay/" + subscription.RelaySubscriptionID.Hex() + "/" + primitive.NewObjectID().Hex()
}

// demand returns how many local Users want what a relay actor delivers.  It is counted from the live
// TagFollow rows every time, never kept as a counter, so two servers can never disagree about it.
func (service *RelaySubscription) demand(session data.Session, kind string, value string) (int64, error) {

	switch kind {

	case model.RelaySubscriptionKindTag:
		return service.tagFollowService.CountFollowers(session, value)
	}

	// Nothing subscribes to instance relays yet
	return 0, nil
}

/******************************************
 * Sync
 ******************************************/

// Sync makes one relay subscription match its demand: when someone wants the tag and no Follow is
// accepted or waiting, it fetches the relay actor and sends a Follow from the @application actor;
// when nobody does, it sends an Undo.  It is idempotent and safe to run on any server.  The Follow
// and Undo are queued post-commit.
func (service *RelaySubscription) Sync(session data.Session, kind string, value string) error {

	const location = "service.RelaySubscription.Sync"

	now := time.Now().Unix()
	relayHost := service.relayHost()

	demand, err := service.demand(session, kind, value)

	if err != nil {
		return derp.Wrap(err, location, "Counting demand", kind, value)
	}

	// Nobody wants this any more: Undo every wanted subscription for it, on any relay
	if demand == 0 {

		subscriptions, err := service.Query(session, exp.Equal("kind", kind).AndEqual("value", value))

		if err != nil {
			return derp.Wrap(err, location, "Querying subscriptions", kind, value)
		}

		for index := range subscriptions {
			if err := service.unsubscribe(session, &subscriptions[index], now); err != nil {
				return derp.Wrap(err, location, "Unsubscribing", kind, value)
			}
		}

		return nil
	}

	// RULE: A domain may switch relay subscriptions off
	if relayHost == "" {
		return nil
	}

	subscription := model.NewRelaySubscription()

	if err := service.LoadByKey(session, relayHost, kind, value, &subscription); err != nil {

		if !derp.IsNotFound(err) {
			return derp.Wrap(err, location, "Loading subscription", kind, value)
		}

		subscription.RelayHost = relayHost
		subscription.Kind = kind
		subscription.Value = value
	}

	return service.subscribe(session, &subscription, now)
}

// subscribe sends a Follow for a subscription that is not accepted, unless one is already waiting
// for its Accept.  A Follow still within its re-send window is sent again with the same id.
func (service *RelaySubscription) subscribe(session data.Session, subscription *model.RelaySubscription, now int64) error {

	const location = "service.RelaySubscription.subscribe"

	switch subscription.StateID {

	case model.RelaySubscriptionStateActive:
		return service.confirmDemand(session, subscription)

	case model.RelaySubscriptionStatePending:

		// A Follow sent moments ago is still waiting for its Accept
		if now-subscription.LastSentDate < relayResendInterval {
			return service.confirmDemand(session, subscription)
		}

		// Within the window, the same Follow goes again, so its Accept still names this record
		if now-subscription.FirstSentDate < relayResendWindow {
			return service.sendFollow(session, subscription, now, "Re-sent Follow")
		}
	}

	// TRAP: buzzrelay stores a Follow's object as written and never matches an un-normalized one, so
	// the Follow names the actor's own id as its GET returns it, never an address we built (D-RELAY-1)
	relayActor, err := service.loadDocument(RelayActorURL(subscription.RelayHost, subscription.Kind, subscription.Value))

	if err != nil {
		return derp.Wrap(err, location, "Loading relay actor", subscription.RelayHost, subscription.Value)
	}

	// RULE: The relay names its own actor; one on another host is not the relay we meant to follow
	relayActorID := relayActor.ID()

	if (relayActorID == "") || (uri.Hostname(relayActorID) != uri.Hostname(subscription.RelayHost)) {
		return derp.BadGateway(location, "Relay actor is not on the relay's host", subscription.RelayHost, relayActorID)
	}

	// A fresh Follow cycle: a new Follow id, so no late Accept of an older Follow can match it
	subscription.RelayActorID = relayActorID
	subscription.FollowActivityID = service.followActivityID(subscription)
	subscription.FirstSentDate = now
	subscription.AcceptedDate = 0

	return service.sendFollow(session, subscription, now, "Sent Follow")
}

// confirmDemand writes a wanted subscription that needs nothing sent, so that this sync conflicts
// with any sync that is ending it at the same moment.
//
// RULE: Two syncs of one tag can interleave across servers.  S1 counts no demand (a follow has not
// committed yet) and goes on to Undo; S2 runs after the follow commits, counts one, and finds the
// subscription still ACTIVE because S1 has not committed either.  Were S2 to return without a write,
// S1 would then commit INACTIVE, and the new follower would get nothing until the sweep.  With this
// write, the two transactions write the same document, MongoDB refuses whichever commits second as a
// write conflict, and the driver runs that one again on a fresh snapshot: S1 then counts the follow
// and keeps the subscription, or S2 finds it INACTIVE and follows again.
func (service *RelaySubscription) confirmDemand(session data.Session, subscription *model.RelaySubscription) error {

	if err := service.Save(session, subscription, "Demand confirmed"); err != nil {
		return derp.Wrap(err, "service.RelaySubscription.confirmDemand", "Saving subscription", subscription.RelaySubscriptionID)
	}

	return nil
}

// sendFollow marks a subscription PENDING, saves it, and queues its Follow post-commit
func (service *RelaySubscription) sendFollow(session data.Session, subscription *model.RelaySubscription, now int64, note string) error {

	subscription.StateID = model.RelaySubscriptionStatePending
	subscription.LastSentDate = now

	if err := service.Save(session, subscription, note); err != nil {
		return derp.Wrap(err, "service.RelaySubscription.sendFollow", "Saving subscription", subscription.RelaySubscriptionID)
	}

	log.Debug().Str("relay", subscription.RelayActorID).Msg("Sending Follow to relay")
	service.outboxService.SendFollow(session, service.actorID, subscription.FollowActivityID, subscription.RelayActorID, "")
	return nil
}

// unsubscribe sends an Undo for a wanted subscription and marks it INACTIVE.  When another wanted
// subscription names the same relay actor, the Undo is not sent: buzzrelay keys a follow by
// (follower, actor), so it would end that one too.
func (service *RelaySubscription) unsubscribe(session data.Session, subscription *model.RelaySubscription, now int64) error {

	const location = "service.RelaySubscription.unsubscribe"

	if !subscription.IsWanted() {
		return nil
	}

	shared, err := service.isActorShared(session, subscription)

	if err != nil {
		return derp.Wrap(err, location, "Checking for a shared relay actor", subscription.RelaySubscriptionID)
	}

	if (subscription.RelayActorID != "") && !shared {
		service.sendUndo(session, subscription)
	}

	subscription.StateID = model.RelaySubscriptionStateInactive
	subscription.LastSentDate = now
	subscription.AcceptedDate = 0

	if err := service.Save(session, subscription, "Sent Undo"); err != nil {
		return derp.Wrap(err, location, "Saving subscription", subscription.RelaySubscriptionID)
	}

	return nil
}

// sendUndo queues, post-commit, an Undo of the subscription's current Follow
func (service *RelaySubscription) sendUndo(session data.Session, subscription *model.RelaySubscription) {

	follow := mapof.Any{
		vocab.PropertyID:     subscription.FollowActivityID,
		vocab.PropertyType:   vocab.ActivityTypeFollow,
		vocab.PropertyActor:  service.actorID,
		vocab.PropertyObject: subscription.RelayActorID,
	}

	service.outboxService.SendUndoFollow(session, service.actorID, follow)
}

// isActorShared returns TRUE if another wanted subscription follows the same relay actor
func (service *RelaySubscription) isActorShared(session data.Session, subscription *model.RelaySubscription) (bool, error) {

	if subscription.RelayActorID == "" {
		return false, nil
	}

	others, err := service.QueryByRelayActorID(session, subscription.RelayActorID)

	if err != nil {
		return false, err
	}

	for _, other := range others {
		if (other.RelaySubscriptionID != subscription.RelaySubscriptionID) && other.IsWanted() {
			return true, nil
		}
	}

	return false, nil
}

/******************************************
 * Inbox
 ******************************************/

// ReceiveAccept records a relay's Accept of our Follow.  It matches the Follow by its id AND the
// relay actor that signed the Accept, so no other actor can activate a subscription.  An Accept
// that matches nothing (an older Follow cycle, or an Undone one) is ignored.
func (service *RelaySubscription) ReceiveAccept(session data.Session, accept streams.Document) error {

	const location = "service.RelaySubscription.ReceiveAccept"

	followID := accept.Object().ID()

	if followID == "" {
		return nil
	}

	subscriptions, err := service.QueryByRelayActorID(session, accept.ActorID())

	if err != nil {
		return derp.Wrap(err, location, "Querying subscriptions", accept.ActorID())
	}

	for index := range subscriptions {

		subscription := &subscriptions[index]

		if (subscription.FollowActivityID != followID) || (subscription.StateID != model.RelaySubscriptionStatePending) {
			continue
		}

		subscription.StateID = model.RelaySubscriptionStateActive
		subscription.AcceptedDate = time.Now().Unix()

		if err := service.Save(session, subscription, "Accepted"); err != nil {
			return derp.Wrap(err, location, "Saving subscription", subscription.RelaySubscriptionID)
		}
	}

	return nil
}

// ReceiveAnnounce takes a post that a subscribed relay delivered, and queues its fan-out post-commit.
// It never fetches the post here: the relay's request is answered at once, and the fan-out task loads
// it.  An Announce from a relay actor that no wanted subscription names is ignored, and when that
// actor is one this domain Undid, the Undo is sent again (at most once per relayUndoResendInterval),
// because the relay evidently never received it.  A delivery through a PENDING subscription proves
// the relay kept the follow (its Accept was lost on the way), so the subscription becomes ACTIVE.
func (service *RelaySubscription) ReceiveAnnounce(session data.Session, announce streams.Document) error {

	const location = "service.RelaySubscription.ReceiveAnnounce"

	subscriptions, err := service.QueryByRelayActorID(session, announce.ActorID())

	if err != nil {
		return derp.Wrap(err, location, "Querying subscriptions", announce.ActorID())
	}

	wanted := false

	for index := range subscriptions {

		subscription := &subscriptions[index]

		if !subscription.IsWanted() {
			continue
		}

		wanted = true

		if subscription.StateID == model.RelaySubscriptionStatePending {

			subscription.StateID = model.RelaySubscriptionStateActive
			subscription.AcceptedDate = time.Now().Unix()

			if err := service.Save(session, subscription, "Delivered (Accept lost)"); err != nil {
				return derp.Wrap(err, location, "Saving subscription", subscription.RelaySubscriptionID)
			}
		}
	}

	if !wanted {
		log.Debug().Str("actor", announce.ActorID()).Msg("Ignoring Announce from an unsubscribed relay actor")
		return service.resendLostUndo(session, subscriptions)
	}

	// buzzrelay's object is the bare post URI
	objectID := announce.Object().ID()

	if objectID == "" {
		return nil
	}

	publishTagFanOut(session, service.queue, service.hostname, objectID)
	return nil
}

// resendLostUndo sends the Undo again for a relay actor that still delivers although every
// subscription to it was ended, at most once per relayUndoResendInterval.  The subscriptions all name
// the same actor, so one Undo covers them; each records when it was sent, which is what throttles
// the next one.  Two servers receiving the same delivery at once may each send one, which is harmless.
func (service *RelaySubscription) resendLostUndo(session data.Session, subscriptions []model.RelaySubscription) error {

	const location = "service.RelaySubscription.resendLostUndo"

	now := time.Now().Unix()
	sent := false

	for index := range subscriptions {

		subscription := &subscriptions[index]

		if subscription.IsWanted() || (subscription.RelayActorID == "") || (subscription.FollowActivityID == "") {
			continue
		}

		if now-subscription.LastSentDate < relayUndoResendInterval {
			continue
		}

		if !sent {
			log.Debug().Str("relay", subscription.RelayActorID).Msg("Re-sending a lost Undo to a relay that still delivers")
			service.sendUndo(session, subscription)
			sent = true
		}

		subscription.LastSentDate = now

		if err := service.Save(session, subscription, "Re-sent Undo"); err != nil {
			return derp.Wrap(err, location, "Saving subscription", subscription.RelaySubscriptionID)
		}
	}

	return nil
}

/******************************************
 * Sweep
 ******************************************/

// Sweep reconciles every relay subscription with its demand, and is safe to run on any server, any
// number of times.  It re-sends Follows still waiting for an Accept (buzzrelay sends its Accept once,
// with no retry), Undoes subscriptions nobody wants or that belong to a relay this domain no longer
// uses, and queues a sync for every followed tag that has no subscription waiting or accepted.  A
// Follow whose re-send window has run out without an Accept counts as no subscription, so its sync
// starts a fresh Follow cycle rather than leaving the tag dead until a new follower arrives.
func (service *RelaySubscription) Sweep(session data.Session) error {

	const location = "service.RelaySubscription.Sweep"

	now := time.Now().Unix()
	relayHost := service.relayHost()

	subscriptions, err := service.Query(session, exp.All())

	if err != nil {
		return derp.Wrap(err, location, "Querying subscriptions")
	}

	covered := make(map[string]bool)

	for index := range subscriptions {

		subscription := &subscriptions[index]

		if !subscription.IsWanted() {
			continue
		}

		// A relay this domain no longer uses
		if subscription.RelayHost != relayHost {
			if err := service.unsubscribe(session, subscription, now); err != nil {
				return derp.Wrap(err, location, "Leaving old relay", subscription.RelaySubscriptionID)
			}
			continue
		}

		demand, err := service.demand(session, subscription.Kind, subscription.Value)

		if err != nil {
			return derp.Wrap(err, location, "Counting demand", subscription.RelaySubscriptionID)
		}

		// Nobody follows it any more
		if demand == 0 {
			if err := service.unsubscribe(session, subscription, now); err != nil {
				return derp.Wrap(err, location, "Unsubscribing orphan", subscription.RelaySubscriptionID)
			}
			continue
		}

		// A Follow still waiting for its Accept goes again, within its window.  Past the window, the
		// tag is left uncovered, and the sync queued below starts a fresh Follow cycle (it fetches the
		// relay actor, which this sweep does not).
		if (subscription.StateID == model.RelaySubscriptionStatePending) && (now-subscription.LastSentDate >= relayResendInterval) {

			if now-subscription.FirstSentDate >= relayResendWindow {
				continue
			}

			if err := service.sendFollow(session, subscription, now, "Re-sent Follow"); err != nil {
				return derp.Wrap(err, location, "Re-sending Follow", subscription.RelaySubscriptionID)
			}
		}

		covered[subscription.Kind+":"+subscription.Value] = true
	}

	// Every followed tag needs a subscription; one that has none gets its own sync task, which
	// fetches the relay actor outside this sweep
	if relayHost != "" {

		values, err := service.tagFollowService.DistinctValues(session)

		if err != nil {
			return derp.Wrap(err, location, "Listing followed tags")
		}

		for _, value := range values {
			if !covered[model.RelaySubscriptionKindTag+":"+value] {
				service.tagFollowService.publishSync(session, model.RelaySubscriptionKindTag, value)
			}
		}
	}

	return nil
}
