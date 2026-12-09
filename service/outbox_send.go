package service

import (
	"slices"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/hannibal/datetime"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
)

// Single-recipient outbound sends, queued post-commit.
//
// These replace the synchronous outbox.Actor.Send{Accept,Follow} calls that used to fire inside
// the request transaction. Each builds the same activity the outbox.Actor builder did, ADDS the
// recipient to the activity's `to` field (so hannibal/sender can resolve the inbox), and hands it
// to the queue via postcommit.Publish — so the signed HTTP delivery happens after commit and is
// independently retryable. The signing key is resolved later, in the sender consumer, via
// SendLocator.Actor(actorURL) — which is why F1 taught that resolver every actor type.
// See POST-COMMIT-FEDERATION.md F3.

// SendAccept queues an "Accept" activity addressed to the accepted activity's actor (typically the
// sender of a Follow request). actorURL is the accepting local actor's canonical URL (actor.ActorID()).
func (service *Outbox) SendAccept(session data.Session, actorURL string, acceptID string, activity streams.Document) {

	accept := mapof.Any{
		vocab.AtContext:      vocab.ContextTypeActivityStreams,
		vocab.PropertyID:     acceptID,
		vocab.PropertyType:   vocab.ActivityTypeAccept,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyObject: activity.Map(),
		// The Accept is delivered to the actor(s) of the accepted activity — i.e. whoever sent the
		// Follow. outbox.Actor.SendAccept sent to activity.Actor().RangeIDs(); mirror that here.
		vocab.PropertyTo: slices.Collect(activity.Actor().RangeIDs()),
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, accept)
}

// SendRejectFollow queues a "Reject" of a follower's Follow, addressed to that follower, so their server
// knows the follow has ended. actorURL is the local actor being followed.
func (service *Outbox) SendRejectFollow(session data.Session, actorURL string, rejectID string, followerURL string) {

	// The Follow is described by its actor and object, which is what Mastodon matches a Reject on,
	// so the original Follow's id is not needed

	reject := mapof.Any{
		vocab.AtContext:     vocab.ContextTypeActivityStreams,
		vocab.PropertyID:    rejectID,
		vocab.PropertyType:  vocab.ActivityTypeReject,
		vocab.PropertyActor: actorURL,
		vocab.PropertyObject: mapof.Any{
			vocab.PropertyType:   vocab.ActivityTypeFollow,
			vocab.PropertyActor:  followerURL,
			vocab.PropertyObject: actorURL,
		},
		vocab.PropertyTo: []string{followerURL},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, reject)
}

// SendFollow queues a "Follow" activity addressed to remoteActorID (the actor being followed).
// actorURL is the following local actor's canonical URL (actor.ActorID()).
// token, when it is not empty, rides on the Follow's task as FollowDeliveryTokenArgument so the report of its delivery can
// be matched to this send.  It is not part of the activity that is delivered: the consumer removes it first.
func (service *Outbox) SendFollow(session data.Session, actorURL string, followID string, remoteActorID string, token string) {

	follow := mapof.Any{
		vocab.AtContext:         vocab.ContextTypeActivityStreams,
		vocab.PropertyID:        followID,
		vocab.PropertyType:      vocab.ActivityTypeFollow,
		vocab.PropertyActor:     actorURL,
		vocab.PropertyObject:    remoteActorID,
		vocab.PropertyPublished: datetime.Now(),
		// Address the Follow to the followed actor so the sender resolves their inbox. (The old
		// outbox.Actor.SendFollow passed the recipient out-of-band; the sender pipeline reads it
		// from the activity's `to`.)
		vocab.PropertyTo: []string{remoteActorID},
	}

	if token != "" {
		follow[FollowDeliveryTokenArgument] = token
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, follow)
}

// SendUndoFollow queues an "Undo" of a Follow activity, addressed to the followed remote actor.
// actorURL is the local follower's canonical URL (actor.ActorID()); follow is the original Follow
// activity (Following.AsJSONLD). The Follow is embedded as the Undo's object so the remote server
// knows which Follow to reverse.
//
// ADDRESSING NOTE (2026-07-14, review): this delivers the Undo to the remote actor being unfollowed
// (follow.object). The prior synchronous path (outbox.Actor.SendUndo) addressed the Undo to the
// Follow's RangeAddressees, which for our Follow JSON-LD is only the local actor itself — and
// outbox.Actor.Send skips self, so the outbound unfollow reached NOBODY. Delivering to the followed
// actor is the spec-correct behavior (https://www.w3.org/TR/activitypub/#undo-activity-outbox) and
// the entire point of an unfollow. This is a behavior FIX; flagged for review.
// See POST-COMMIT-FEDERATION.md F4.
func (service *Outbox) SendUndoFollow(session data.Session, actorURL string, follow mapof.Any, options ...queue.TaskOption) {

	undo := mapof.Any{
		vocab.AtContext:         vocab.ContextTypeActivityStreams,
		vocab.PropertyType:      vocab.ActivityTypeUndo,
		vocab.PropertyActor:     actorURL,
		vocab.PropertyObject:    follow,
		vocab.PropertyPublished: datetime.Now(),
		vocab.PropertyTo:        []string{follow.GetString(vocab.PropertyObject)},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, undo, options...)
}

// SendAnnounce queues an "Announce" (boost) of object, addressed as a standard public boost:
// to:[Public], cc:[followersURL]. actorURL is the boosting actor's canonical URL (actor.ActorID());
// followersURL is that actor's followers-collection URI, which SendLocator.Recipient resolves to
// each ActivityPub follower's inbox (F1 signs as the actor; W6 taught the resolver stream/search
// followers). Replaces the synchronous outbox.Actor.SendAnnounce — delivery is now post-commit and
// per-recipient retryable. See POST-COMMIT-FEDERATION.md F3 (W6, option B).
//
// NOTE: the old outbox.Actor.SendAnnounce ALSO delivered to the boosted object's own addressees
// (object.RangeAddressees()); this standard-boost addressing intentionally does not — a boost
// reaches the booster's followers + Public, not the original post's private audience.
func (service *Outbox) SendAnnounce(session data.Session, actorURL string, announceID string, object streams.Document, followersURL string) {

	announce := mapof.Any{
		vocab.AtContext:         vocab.ContextTypeActivityStreams,
		vocab.PropertyID:        announceID,
		vocab.PropertyType:      vocab.ActivityTypeAnnounce,
		vocab.PropertyActor:     actorURL,
		vocab.PropertyObject:    object.Map(),
		vocab.PropertyPublished: datetime.Now(),
		vocab.PropertyTo:        []string{vocab.NamespacePublic},
		vocab.PropertyCC:        []string{followersURL},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, announce)
}

/******************************************
 * FEP-7aa9 Featured Collections
 ******************************************/

// SendFeatureRequest queues a FeatureRequest from a local publication (actorURL) asking a remote actor to consent
// to being featured in the publication's collection (collectionURL).  requestID is the request's own id, which
// the remote server's Accept or Reject names as its object.
func (service *Outbox) SendFeatureRequest(session data.Session, actorURL string, requestID string, remoteActorID string, collectionURL string) {

	request := mapof.Any{
		vocab.AtContext:          featureActivityContext(),
		vocab.PropertyID:         requestID,
		vocab.PropertyType:       model.ActivityTypeFeatureRequest,
		vocab.PropertyActor:      actorURL,
		vocab.PropertyObject:     remoteActorID,
		vocab.PropertyInstrument: collectionURL,
		vocab.PropertyPublished:  datetime.Now(),
		vocab.PropertyTo:         []string{remoteActorID},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, request)
}

// SendFeatureAccept queues the Accept of a FeatureRequest, addressed to the requesting actor alone.  Its result
// is the URL of the stamp that proves the consent.  Its id is derived from the stamp and the request, so a
// repeated request is answered with a new Accept (a receiver that deduplicates by id would otherwise drop it)
// that names the same stamp.
func (service *Outbox) SendFeatureAccept(session data.Session, actorURL string, requestID string, authorizationURL string, requesterActorID string) {

	accept := mapof.Any{
		vocab.AtContext:      featureActivityContext(),
		vocab.PropertyID:     authorizationURL + "#accept-" + shortHash(requestID),
		vocab.PropertyType:   vocab.ActivityTypeAccept,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyObject: requestID,
		vocab.PropertyResult: authorizationURL,
		vocab.PropertyTo:     []string{requesterActorID},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, accept)
}

// SendFeatureReject queues the Reject of a FeatureRequest, addressed to the requesting actor alone
func (service *Outbox) SendFeatureReject(session data.Session, actorURL string, requestID string, requesterActorID string) {

	reject := mapof.Any{
		vocab.AtContext:      featureActivityContext(),
		vocab.PropertyID:     actorURL + "#feature-reject-" + shortHash(requestID),
		vocab.PropertyType:   vocab.ActivityTypeReject,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyObject: requestID,
		vocab.PropertyTo:     []string{requesterActorID},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, reject)
}

// SendFeatureAuthorizationDelete queues the Delete that revokes a stamp, with the stamp embedded as its object
// (FEP-7aa9), addressed to the collection's owner alone
func (service *Outbox) SendFeatureAuthorizationDelete(session data.Session, actorURL string, authorization mapof.Any, requesterActorID string) {

	// The embedded stamp carries its own @context; the activity's context covers it
	object := mapof.Any{}
	for key, value := range authorization {
		if key != vocab.AtContext {
			object[key] = value
		}
	}

	remove := mapof.Any{
		vocab.AtContext:         featureActivityContext(),
		vocab.PropertyID:        authorization.GetString(vocab.PropertyID) + "#delete",
		vocab.PropertyType:      vocab.ActivityTypeDelete,
		vocab.PropertyActor:     actorURL,
		vocab.PropertyObject:    object,
		vocab.PropertyPublished: datetime.Now(),
		vocab.PropertyTo:        []string{requesterActorID},
	}

	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, remove)
}

/******************************************
 * FEP-044f Quote Posts
 ******************************************/

// quoteRequestObject describes a QuoteRequest by its id, actor, object, and instrument, as Mastodon embeds it in
// its Accept and Reject.  The instrument is named by id only, so the answer never embeds the quote post.
func quoteRequestObject(request QuoteRequest) mapof.Any {
	return mapof.Any{
		vocab.PropertyID:         request.ID,
		vocab.PropertyType:       vocab.ActivityTypeQuoteRequest,
		vocab.PropertyActor:      request.QuoterActorID,
		vocab.PropertyObject:     request.ObjectID,
		vocab.PropertyInstrument: request.InstrumentID,
	}
}

// SendQuoteAccept queues the Accept of a QuoteRequest, addressed to the requesting actor alone.  Its result is
// the URL of the stamp that proves the consent.  Its id is derived from the stamp and the request, so a repeated
// request is answered with a new Accept (a receiver that deduplicates by id would otherwise drop it) that names
// the same stamp.
func (service *Outbox) SendQuoteAccept(session data.Session, actorURL string, request QuoteRequest, authorizationURL string) {
	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, QuoteAcceptJSONLD(actorURL, request, authorizationURL))
}

// QuoteAcceptJSONLD returns the Accept of a QuoteRequest that SendQuoteAccept sends
func QuoteAcceptJSONLD(actorURL string, request QuoteRequest, authorizationURL string) mapof.Any {
	return mapof.Any{
		vocab.AtContext:      model.QuoteAuthorizationContext(),
		vocab.PropertyID:     authorizationURL + "#accept-" + shortHash(request.ID),
		vocab.PropertyType:   vocab.ActivityTypeAccept,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyObject: quoteRequestObject(request),
		vocab.PropertyResult: authorizationURL,
		vocab.PropertyTo:     []string{request.QuoterActorID},
	}
}

// SendQuoteReject queues the Reject of a QuoteRequest, addressed to the requesting actor alone
func (service *Outbox) SendQuoteReject(session data.Session, actorURL string, request QuoteRequest) {
	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, QuoteRejectJSONLD(actorURL, request))
}

// QuoteRejectJSONLD returns the Reject of a QuoteRequest that SendQuoteReject sends
func QuoteRejectJSONLD(actorURL string, request QuoteRequest) mapof.Any {
	return mapof.Any{
		vocab.AtContext:      model.QuoteAuthorizationContext(),
		vocab.PropertyID:     actorURL + "#quote-reject-" + shortHash(request.ID),
		vocab.PropertyType:   vocab.ActivityTypeReject,
		vocab.PropertyActor:  actorURL,
		vocab.PropertyObject: quoteRequestObject(request),
		vocab.PropertyTo:     []string{request.QuoterActorID},
	}
}

// SendQuoteAuthorizationDelete queues the Delete that revokes a stamp (FEP-044f), with the stamp embedded as its
// object, as Mastodon sends it.  The stamp names the quote and the quoted post by id only, so nothing either one
// says is sent.  It is addressed to the quoter, who must forward it to the quote post's audience, and to the
// quoted author's own followers, whose servers are the likeliest to have shown the quote: a server that holds
// the quote revokes it on a Delete from the quoted author, whoever it was addressed to.
func (service *Outbox) SendQuoteAuthorizationDelete(session data.Session, actorURL string, authorization mapof.Any, quoterActorID string) {
	postcommit.Publish(session, service.queue, sender.OutboxSendToAllRecipients, QuoteAuthorizationDeleteJSONLD(actorURL, authorization, quoterActorID))
}

// QuoteAuthorizationDeleteJSONLD returns the Delete that SendQuoteAuthorizationDelete sends
func QuoteAuthorizationDeleteJSONLD(actorURL string, authorization mapof.Any, quoterActorID string) mapof.Any {

	// The embedded stamp carries its own @context; the activity's context covers it
	object := mapof.Any{}
	for key, value := range authorization {
		if key != vocab.AtContext {
			object[key] = value
		}
	}

	return mapof.Any{
		vocab.AtContext:         model.QuoteAuthorizationContext(),
		vocab.PropertyID:        authorization.GetString(vocab.PropertyID) + "#delete",
		vocab.PropertyType:      vocab.ActivityTypeDelete,
		vocab.PropertyActor:     actorURL,
		vocab.PropertyObject:    object,
		vocab.PropertyPublished: datetime.Now(),
		vocab.PropertyTo:        []string{quoterActorID},

		// Public, as Mastodon addresses it, so a receiver that acts only on a public Delete still revokes
		// the stamp; the sender skips it.  The author's followers are delivered to.
		vocab.PropertyCC: []string{vocab.NamespacePublic, actorURL + "/pub/followers"},
	}
}
