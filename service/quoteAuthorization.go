package service

import (
	"slices"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskProcessQuoteRequest answers a FEP-044f QuoteRequest that a local author's inbox accepted.  The inbox
// queues it post-commit, because answering means loading the quote post from the quoter's server, and an inbox
// handler never fetches from another server.
const TaskProcessQuoteRequest = "ProcessQuoteRequest"

// TaskFinishQuoteRevoke finishes the revocation of one stamp whose first attempt failed partway (uncounting it,
// taking it out of shares, revoking local newsfeed copies, sending the Delete).  Each step can be repeated, so
// the task is retried with the queue's backoff until all of them succeed.
const TaskFinishQuoteRevoke = "FinishQuoteRevoke"

// quoteAuthorizationPageSize is how many live stamps one page of a scan reads
const quoteAuthorizationPageSize = 100

// quoteAuthorizationMaxPages bounds a scan of one author's (or one Stream's) live stamps
const quoteAuthorizationMaxPages = 1000

// quoteStreams is the part of the Stream service that a QuoteAuthorization reads and writes (a seam, so tests
// can answer without building the whole Stream service)
type quoteStreams interface {
	LoadByURL(session data.Session, streamURL string, result *model.Stream) error
	LoadByID(session data.Session, streamID primitive.ObjectID, result *model.Stream) error
	AddResponseCollectionItem(session data.Session, targetURL string, activityType string, activityURL string) error
	RemoveResponseCollectionItem(session data.Session, targetURL string, activityType string, activityURL string) error
}

// quoteNotifier sends the QUOTE notification (a seam, as quoteStreams is)
type quoteNotifier interface {
	NotifyQuote(session data.Session, recipient *model.User, activity streams.Document, quotePost streams.Document, stream *model.Stream) error
}

// QuoteAuthorization answers FEP-044f QuoteRequests for local authors, and keeps the stamps
// (QuoteAuthorization records) that prove an author consented to a quote of one of their Streams.  See "A
// quote of a local Stream is consented to by a stamp" in AGENTS.md.
type QuoteAuthorization struct {
	activityService     *ActivityStream
	followerService     *Follower
	newsFeedService     *NewsFeed
	notificationService quoteNotifier
	outboxService       *Outbox
	ruleService         *Rule
	streamService       quoteStreams
	queue               *queue.Queue
	host                string
	hostname            string
}

// NewQuoteAuthorization returns a fully initialized QuoteAuthorization service
func NewQuoteAuthorization() QuoteAuthorization {
	return QuoteAuthorization{}
}

/******************************************
 * Lifecycle Methods
 ******************************************/

// Refresh updates any stateful data that is cached inside this service.
func (service *QuoteAuthorization) Refresh(factory *Factory) {
	service.activityService = factory.ActivityStream()
	service.followerService = factory.Follower()
	service.newsFeedService = factory.NewsFeed()
	service.notificationService = factory.Notification()
	service.outboxService = factory.Outbox()
	service.ruleService = factory.Rule()
	service.streamService = factory.Stream()
	service.queue = factory.Queue()
	service.host = factory.Host()
	service.hostname = factory.Hostname()
}

// Close stops any background processes controlled by this service
func (service *QuoteAuthorization) Close() {
	// Nothing to do here.
}

/******************************************
 * Common Data Methods
 ******************************************/

// collection returns the QuoteAuthorization collection for the provided database session
func (service *QuoteAuthorization) collection(session data.Session) data.Collection {
	return session.Collection("QuoteAuthorization")
}

// LoadLive loads one live (not revoked) stamp that an author granted
func (service *QuoteAuthorization) LoadLive(session data.Session, userID primitive.ObjectID, quoteAuthorizationID primitive.ObjectID, result *model.QuoteAuthorization) error {

	criteria := exp.Equal("_id", quoteAuthorizationID).AndEqual("userId", userID).AndEqual("deleteDate", 0)

	if err := service.collection(session).Load(criteria, result); err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.LoadLive", "Loading QuoteAuthorization", quoteAuthorizationID)
	}

	return nil
}

// QueryLiveByStream returns the newest live stamps of one Stream, at most `maxRows`: the quotes its author
// approved, which a template lists under the Stream's responses
func (service *QuoteAuthorization) QueryLiveByStream(session data.Session, streamID primitive.ObjectID, maxRows int) ([]model.QuoteAuthorization, error) {

	result := make([]model.QuoteAuthorization, 0, maxRows)
	criteria := exp.Equal("streamId", streamID).AndEqual("deleteDate", 0)

	if err := service.collection(session).Query(&result, criteria, option.SortDesc("_id"), option.MaxRows(int64(maxRows))); err != nil {
		return nil, derp.Wrap(err, "service.QuoteAuthorization.QueryLiveByStream", "Querying QuoteAuthorizations", streamID)
	}

	return result, nil
}

// rangeLive calls `fn` for every live stamp matching `criteria`, newest first (see rangeWhere)
func (service *QuoteAuthorization) rangeLive(session data.Session, criteria exp.Expression, fn func(*model.QuoteAuthorization) (bool, error)) error {
	return service.rangeWhere(session, criteria.AndEqual("deleteDate", 0), fn)
}

// rangeWhere calls `fn` for every stamp matching `criteria`, newest first, one page at a time, until `fn`
// returns FALSE or no stamp is left.  Each page starts below the last _id read, so it always progresses, and
// the number of pages is bounded.
func (service *QuoteAuthorization) rangeWhere(session data.Session, criteria exp.Expression, fn func(*model.QuoteAuthorization) (bool, error)) error {

	const location = "service.QuoteAuthorization.rangeWhere"

	beforeID := primitive.NilObjectID

	for range quoteAuthorizationMaxPages {

		page := make([]model.QuoteAuthorization, 0, quoteAuthorizationPageSize)
		pageCriteria := criteria

		if !beforeID.IsZero() {
			pageCriteria = pageCriteria.AndLessThan("_id", beforeID)
		}

		if err := service.collection(session).Query(&page, pageCriteria, option.SortDesc("_id"), option.MaxRows(quoteAuthorizationPageSize)); err != nil {
			return derp.Wrap(err, location, "Querying QuoteAuthorizations")
		}

		for index := range page {

			next, err := fn(&page[index])

			if err != nil {
				return derp.Wrap(err, location, "Processing QuoteAuthorization", page[index].QuoteAuthorizationID)
			}

			if !next {
				return nil
			}
		}

		if len(page) < quoteAuthorizationPageSize {
			return nil
		}

		beforeID = page[len(page)-1].QuoteAuthorizationID
	}

	derp.Report(derp.Internal(location, "Stopped scanning QuoteAuthorizations after the page limit"))
	return nil
}

/******************************************
 * Deciding
 ******************************************/

// quoteDecision is everything the consent rule reads about one quote of one Stream
type quoteDecision struct {
	Published bool   // The Stream is published now
	Policy    string // The Stream's effective quote policy (model.Stream.EffectiveQuotePolicy), which is "nobody" for a Stream that is not public
	SelfQuote bool   // The quoter is the Stream's author
	Follower  bool   // The quoter follows the author (a Follower record of the author's), which "followers" requires
	Blocked   bool   // The author's rules (or the server's) block OR mute the quoter, by actor or domain
}

// approves is the whole consent rule for a quote of a local Stream, and it is Mastodon's
// (Status::InteractionPolicyConcern#quote_policy_for_account): an author may always quote their own published
// post; anyone else is approved while the Stream is published, its policy is "everyone", or "followers" and they
// follow the author, and the author's rules neither block nor mute them.  Emissary has no manual approval, so
// there is no third answer, and the answer always matches the policy the Stream publishes as
// interactionPolicy.canQuote.
func (decision quoteDecision) approves() bool {

	if !decision.Published {
		return false
	}

	if decision.SelfQuote {
		return true
	}

	if decision.Blocked {
		return false
	}

	switch decision.Policy {

	case model.QuotePolicyEveryone:
		return true

	case model.QuotePolicyFollowers:
		return decision.Follower
	}

	return false
}

// Decide returns whether an author consents to `quoterActorID` quoting `stream`
func (service *QuoteAuthorization) Decide(session data.Session, stream *model.Stream, quoterActorID string) (bool, error) {

	const location = "service.QuoteAuthorization.Decide"

	decision := quoteDecision{
		Published: stream.IsPublished() && !stream.IsDeleted(),
		Policy:    stream.EffectiveQuotePolicy(),
		SelfQuote: (quoterActorID != "") && (quoterActorID == stream.AttributedTo.ProfileURL),
	}

	if decision.SelfQuote || !decision.Published || (decision.Policy == model.QuotePolicyNobody) {
		return decision.approves(), nil
	}

	blocked, err := service.filtersActor(session, stream.AttributedTo.UserID, quoterActorID)

	if err != nil {
		return false, derp.Wrap(err, location, "Checking rules", stream.StreamID)
	}

	decision.Blocked = blocked

	if decision.Policy == model.QuotePolicyFollowers {

		follower, err := service.isFollower(session, stream.AttributedTo.UserID, quoterActorID)

		if err != nil {
			return false, derp.Wrap(err, location, "Checking follower", stream.StreamID)
		}

		decision.Follower = follower
	}

	return decision.approves(), nil
}

// isFollower returns TRUE when an actor follows a local User through ActivityPub: this server holds a Follower
// record for it, which is exactly what Mastodon checks (`other_account.following?(account)`).  It reads only
// this server's own records, so a remote quoter's claim to follow is never trusted.
func (service *QuoteAuthorization) isFollower(session data.Session, userID primitive.ObjectID, actorID string) (bool, error) {

	if (service.followerService == nil) || (actorID == "") {
		return false, nil
	}

	follower := model.NewFollower()
	criteria := exp.Equal("type", model.FollowerTypeUser).
		AndEqual("parentId", userID).
		AndEqual("actor.profileUrl", actorID).
		AndEqual("method", model.FollowerMethodActivityPub)

	if err := service.followerService.Load(session, criteria, &follower); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, "service.QuoteAuthorization.isFollower", "Loading Follower", userID)
	}

	return true, nil
}

// filtersActor returns TRUE when an author's rules (or this server's) block or mute an actor, by its own id or
// its domain.  MUTE counts here, as it does for notifications: a muted account is not invited to quote.
func (service *QuoteAuthorization) filtersActor(session data.Session, userID primitive.ObjectID, actorID string) (bool, error) {

	if service.ruleService == nil {
		return false, nil
	}

	disposition, err := service.ruleService.DispositionForKeys(session, userID, model.ActorMatchKeys(actorID), time.Now().Unix())

	if err != nil {
		return false, derp.Wrap(err, "service.QuoteAuthorization.filtersActor", "Checking rules", userID)
	}

	return disposition.IsFiltered(), nil
}

/******************************************
 * Receiving a QuoteRequest
 ******************************************/

// QuoteRequest is what this server reads from an inbound QuoteRequest, before anything is loaded
type QuoteRequest struct {
	ID            string // The request's own id, which the Accept or Reject names
	QuoterActorID string // The signed actor that sent it
	ObjectID      string // The quoted object: a Stream on this server
	InstrumentID  string // The quote post, on the quoter's own origin
}

// ParseQuoteRequest binds an inbound QuoteRequest to the actor that signed it, reading only the activity
// itself.  The quoted object must be on this server (`host`, with its scheme), and the quote post must be on
// the signing actor's own origin: an actor may ask only for its own server's posts, so nobody can obtain a
// stamp naming another server's post (BUG-223's origin binding).  activitypub.ReceiveRequest has already bound
// the request's id to that origin.  An embedded instrument is read for its id alone, and never trusted: the
// task loads the quote post from its origin.
func ParseQuoteRequest(host string, activity streams.Document) (QuoteRequest, error) {

	const location = "service.ParseQuoteRequest"

	result := QuoteRequest{
		ID:            activity.ID(),
		QuoterActorID: activity.ActorID(),
		ObjectID:      activity.Object().ID(),
		InstrumentID:  activity.Instrument().ID(),
	}

	if result.ID == "" {
		return result, derp.BadRequest(location, "QuoteRequest must have an id")
	}

	if result.QuoterActorID == "" {
		return result, derp.BadRequest(location, "QuoteRequest must have an actor")
	}

	// RULE: The quoted object is on this server
	if (result.ObjectID == "") || !sameOrigin(result.ObjectID, host) {
		return result, derp.BadRequest(location, "QuoteRequest object must be a post on this server", result.ObjectID)
	}

	// RULE: The quote post is on the signing actor's own origin
	if !isActorURL(result.InstrumentID) || !sameOrigin(result.InstrumentID, result.QuoterActorID) {
		return result, derp.Forbidden(location, "QuoteRequest instrument must be a post on the requesting actor's origin", result.QuoterActorID)
	}

	return result, nil
}

// IsQuoteRequest returns TRUE when an activity is a FEP-044f QuoteRequest, in its compact or full type
func IsQuoteRequest(activity streams.Document) bool {
	switch activity.Type() {
	case vocab.ActivityTypeQuoteRequest, "https://w3id.org/fep/044f#QuoteRequest":
		return true
	}
	return false
}

// ReceiveRequest accepts a QuoteRequest delivered to a local author's inbox and queues TaskProcessQuoteRequest
// post-commit.  It reads nothing from the network and nothing from the database: everything that needs either
// runs in the task.
func (service *QuoteAuthorization) ReceiveRequest(session data.Session, user *model.User, activity streams.Document) error {

	const location = "service.QuoteAuthorization.ReceiveRequest"

	request, err := ParseQuoteRequest(service.host, activity)

	if err != nil {
		return derp.Wrap(err, location, "Reading QuoteRequest")
	}

	postcommit.Publish(session, service.queue, TaskProcessQuoteRequest, mapof.Any{
		"hostname":     service.hostname,
		"userId":       user.UserID.Hex(),
		"requestId":    request.ID,
		"actorId":      request.QuoterActorID,
		"objectId":     request.ObjectID,
		"instrumentId": request.InstrumentID,
	}, queue.WithSignature(TaskProcessQuoteRequest+":"+service.hostname+":"+request.ID))

	return nil
}

// ProcessRequest answers one QuoteRequest for a local author: it loads the quoted Stream, decides with the
// author's policy and rules, loads the quote post from its origin through the author's own client, checks
// that it really quotes this Stream and is by the requester, and then mints (or finds) the stamp and sends an
// Accept, or sends a Reject.  The answer is addressed to the requester alone and queued post-commit.  A request
// that creates a stamp notifies the author (QUOTE); a repeated one is answered with the same stamp and
// notifies nobody.
//
// A request for a post this author does not own, or that is not on this server, is dropped without an answer:
// it names nothing this author can speak for.
func (service *QuoteAuthorization) ProcessRequest(session data.Session, user *model.User, request QuoteRequest) error {

	const location = "service.QuoteAuthorization.ProcessRequest"

	stream := model.NewStream()

	if err := service.streamService.LoadByURL(session, request.ObjectID, &stream); err != nil {

		if derp.IsNotFound(err) {
			service.outboxService.SendQuoteReject(session, user.ActivityPubURL(), request)
			return nil
		}

		return derp.Wrap(err, location, "Loading quoted Stream", request.ObjectID)
	}

	// RULE: Only the Stream's author answers for it
	if stream.AttributedTo.UserID != user.UserID {
		log.Debug().Str("location", location).Str("object", request.ObjectID).Msg("Dropping a QuoteRequest for a Stream this User did not write")
		return nil
	}

	approved, err := service.Decide(session, &stream, request.QuoterActorID)

	if err != nil {
		return derp.Wrap(err, location, "Deciding QuoteRequest", stream.StreamID)
	}

	if !approved {
		service.outboxService.SendQuoteReject(session, user.ActivityPubURL(), request)
		return nil
	}

	// Load the quote post from its own origin, through the author's client, so the author's rules apply to it
	quotePost, err := service.activityService.UserClient(user.UserID).Load(request.InstrumentID)

	if err != nil {

		// A post that is gone or refused cannot be checked, so it is not approved
		if derp.IsClientError(err) && !isTooManyRequests(err) {
			service.outboxService.SendQuoteReject(session, user.ActivityPubURL(), request)
			return nil
		}

		return derp.Wrap(err, location, "Loading quote post", request.InstrumentID)
	}

	if !quotePostMatches(quotePost, request, stream.ActivityPubURL()) {
		service.outboxService.SendQuoteReject(session, user.ActivityPubURL(), request)
		return nil
	}

	authorization, err := service.Grant(session, user, &stream, quotePost, request.QuoterActorID, request.ID, model.QuoteKindFEP044f)

	if err != nil {
		return derp.Wrap(err, location, "Granting QuoteAuthorization", stream.StreamID)
	}

	service.outboxService.SendQuoteAccept(session, user.ActivityPubURL(), request, authorization.URL(user.ActivityPubURL()))

	// A failed notification does not undo the consent, but the task is retried until it is sent
	if err := service.notifyOnce(session, user, &authorization, service.requestDocument(request), quotePost, &stream); err != nil {
		return derp.Wrap(err, location, "Notifying the quoted author", user.UserID)
	}

	return nil
}

// requestDocument rebuilds the QuoteRequest for a notification, with its actor loaded through the author's
// client so the notification can name them.  It runs in the task, never in the inbox.
func (service *QuoteAuthorization) requestDocument(request QuoteRequest) streams.Document {

	actor := any(request.QuoterActorID)

	if service.activityService != nil {
		if loaded, err := service.activityService.AppClient().Load(request.QuoterActorID); err == nil {
			actor = loaded.Map()
		}
	}

	return streams.NewDocument(mapof.Any{
		vocab.PropertyID:         request.ID,
		vocab.PropertyType:       vocab.ActivityTypeQuoteRequest,
		vocab.PropertyActor:      actor,
		vocab.PropertyObject:     request.ObjectID,
		vocab.PropertyInstrument: request.InstrumentID,
	})
}

// quotePostMatches returns TRUE when a loaded quote post is the one the request named, is written by the
// requester, and quotes the Stream (by FEP-044f's `quote`, or the compatible properties)
func quotePostMatches(quotePost streams.Document, request QuoteRequest, streamURL string) bool {

	if quotePost.ID() != request.InstrumentID {
		return false
	}

	if quotePost.AttributedTo().ID() != request.QuoterActorID {
		return false
	}

	return slices.Contains(QuoteURLs(quotePost), streamURL)
}

// isTooManyRequests returns TRUE when an error is a 429
func isTooManyRequests(err error) bool {
	tooMany, _ := derp.IsTooManyRequests(err)
	return tooMany
}

/******************************************
 * Granting
 ******************************************/

// Grant returns the live stamp for one quote of a Stream, creating it when there is none.  It is one atomic
// upsert, so a repeated or concurrent request for the same quote returns the same stamp.  The quote is then
// counted on the Stream by whichever call claims the stamp's `counted` flag, so a call that fails after the
// insert is made good by its retry (a task, which the queue retries with backoff), and no call counts it twice.
//
// `quotePost` is the quote post as loaded (or the dd4b Announce).  Whether it is public is recorded on the
// stamp, so a quote that was itself followers-only or direct is never listed to anyone but the author.
func (service *QuoteAuthorization) Grant(session data.Session, user *model.User, stream *model.Stream, quotePost streams.Document, quoterActorID string, requestID string, kind string) (model.QuoteAuthorization, error) {

	const location = "service.QuoteAuthorization.Grant"

	grant := queries.QuoteAuthorizationGrant{
		UserID:        user.UserID,
		StreamID:      stream.StreamID,
		TargetURL:     stream.ActivityPubURL(),
		QuoteURI:      quotePost.ID(),
		QuoterActorID: quoterActorID,
		RequestID:     requestID,
		QuoteIsPublic: IsPubliclyVisible(quotePost),
		Kind:          kind,
	}

	result, _, err := queries.UpsertQuoteAuthorization(session.Context(), service.collection(session), grant, time.Now().UnixMilli())

	if err != nil {
		return result, derp.Wrap(err, location, "Granting QuoteAuthorization", stream.StreamID)
	}

	if err := service.setCounted(session, &result, true); err != nil {
		return result, derp.Wrap(err, location, "Counting quote", stream.StreamID)
	}

	return result, nil
}

// once runs `step` only for the caller that sets one of a stamp's flags to `value` (queries.QuoteAuthorizationClaim),
// so concurrent callers and retries do it once.  A failed step gives the flag back, so the next attempt does it
// again.  A caller that finds the flag already set does nothing.
func (service *QuoteAuthorization) once(session data.Session, authorizationID primitive.ObjectID, flag string, value bool, step func() error) error {

	claimed, err := queries.QuoteAuthorizationClaim(session.Context(), service.collection(session), authorizationID, flag, value)

	if err != nil {
		return err
	}

	if !claimed {
		return nil
	}

	stepErr := step()

	if stepErr == nil {
		return nil
	}

	if _, err := queries.QuoteAuthorizationClaim(session.Context(), service.collection(session), authorizationID, flag, !value); err != nil {
		derp.Report(derp.Wrap(err, "service.QuoteAuthorization.once", "Giving back a flag after a failed step", authorizationID, flag))
	}

	return stepErr
}

// setCounted adds a stamp to the Stream's quoteCount (`counted` TRUE) or takes it out (FALSE), once
func (service *QuoteAuthorization) setCounted(session data.Session, authorization *model.QuoteAuthorization, counted bool) error {

	delta := 1

	if !counted {
		delta = -1
	}

	return service.once(session, authorization.QuoteAuthorizationID, model.QuoteFlagCounted, counted, func() error {
		return queries.StreamIncrementQuoteCount(session.Context(), session.Collection("Stream"), authorization.StreamID, delta)
	})
}

// notifyOnce tells the quoted author about a quote (QUOTE), once per stamp, however many times the request or
// the task that carries it is delivered
func (service *QuoteAuthorization) notifyOnce(session data.Session, user *model.User, authorization *model.QuoteAuthorization, activity streams.Document, quotePost streams.Document, stream *model.Stream) error {

	return service.once(session, authorization.QuoteAuthorizationID, model.QuoteFlagNotified, true, func() error {
		return service.notificationService.NotifyQuote(session, user, activity, quotePost, stream)
	})
}

// IsServable returns TRUE while the author still consents to the stamp being shown: the Stream is live,
// published, and accepts quotes, and the author's rules do not block or mute the quoter.  The stamp's URL
// answers 404 otherwise, so a stamp that a revocation missed (one minted on another server at the same moment
// the author closed quoting) never verifies.
func (service *QuoteAuthorization) IsServable(session data.Session, authorization *model.QuoteAuthorization) bool {

	// RULE: A dd4b quote's consent is its place in the shares collection, never a stamp
	if authorization.Kind == model.QuoteKindFEP_dd4b {
		return false
	}

	stream := model.NewStream()

	if err := service.streamService.LoadByID(session, authorization.StreamID, &stream); err != nil {
		return false
	}

	if stream.AttributedTo.UserID != authorization.UserID {
		return false
	}

	approved, err := service.Decide(session, &stream, authorization.QuoterActorID)

	if err != nil {
		derp.Report(derp.Wrap(err, "service.QuoteAuthorization.IsServable", "Deciding", authorization.QuoteAuthorizationID))
		return false
	}

	return approved
}

/******************************************
 * Revoking
 ******************************************/

// RevokeForStream revokes every live stamp of a Stream, because its author closed quoting, made it private,
// unpublished it, or deleted it.  Each quoter is sent its own Delete, post-commit.  A Stream with no stamps
// costs one indexed query.
func (service *QuoteAuthorization) RevokeForStream(session data.Session, stream *model.Stream) error {

	if err := service.finishRevokes(session, exp.Equal("streamId", stream.StreamID)); err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.RevokeForStream", "Finishing earlier revocations", stream.StreamID)
	}

	err := service.rangeLive(session, exp.Equal("streamId", stream.StreamID), func(authorization *model.QuoteAuthorization) (bool, error) {
		return true, service.revoke(session, authorization)
	})

	if err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.RevokeForStream", "Revoking QuoteAuthorizations", stream.StreamID)
	}

	return nil
}

// Detach revokes one stamp at its author's request: the quoted author takes their post out of one quote, as
// Bluesky's "Detach quote" and Mastodon's "Remove my post from this quote" do.  The quote post itself stays
// where it is; its server is sent the Delete and must show it as no longer approved.  The stamp must be the
// User's own, so nobody can detach another author's post.  Detaching a stamp that is already revoked finishes
// whatever its revocation still owes and succeeds, so a retry after a partial failure completes it.
func (service *QuoteAuthorization) Detach(session data.Session, userID primitive.ObjectID, quoteAuthorizationID primitive.ObjectID) error {

	const location = "service.QuoteAuthorization.Detach"

	authorization := model.NewQuoteAuthorization()

	// RULE: Scoped to the User, live or already revoked
	criteria := exp.Equal("_id", quoteAuthorizationID).AndEqual("userId", userID)

	if err := service.collection(session).Load(criteria, &authorization); err != nil {
		return derp.Wrap(err, location, "Loading QuoteAuthorization", quoteAuthorizationID)
	}

	if err := service.revoke(session, &authorization); err != nil {
		return derp.Wrap(err, location, "Revoking QuoteAuthorization", quoteAuthorizationID)
	}

	return nil
}

// RevokeUnlessQuotable revokes each of a Stream's stamps that its current policy would no longer approve.
// Stream.Save calls it on every save, so closing quoting, narrowing it to followers, sharing the Stream with
// fewer people, or unpublishing it revokes what was approved before, and each quoter is told.  A stamp the
// policy still approves is kept.  A Stream with no stamps costs one indexed query.
func (service *QuoteAuthorization) RevokeUnlessQuotable(session data.Session, stream *model.Stream) error {

	if err := service.finishRevokes(session, exp.Equal("streamId", stream.StreamID)); err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.RevokeUnlessQuotable", "Finishing earlier revocations", stream.StreamID)
	}

	err := service.rangeLive(session, exp.Equal("streamId", stream.StreamID), func(authorization *model.QuoteAuthorization) (bool, error) {

		approved, err := service.Decide(session, stream, authorization.QuoterActorID)

		if err != nil {
			return false, err
		}

		if approved {
			return true, nil
		}

		return true, service.revoke(session, authorization)
	})

	if err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.RevokeUnlessQuotable", "Revoking QuoteAuthorizations", stream.StreamID)
	}

	return nil
}

// RevokeForMatchKey revokes every live stamp an author granted to a quoter that a Rule's MatchKey names (an
// ACTOR or DOMAIN block or mute), using the rule engine's own key comparison
func (service *QuoteAuthorization) RevokeForMatchKey(session data.Session, userID primitive.ObjectID, matchKey string) error {

	if matchKey == "" {
		return nil
	}

	if err := service.finishRevokes(session, exp.Equal("userId", userID)); err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.RevokeForMatchKey", "Finishing earlier revocations", userID)
	}

	err := service.rangeLive(session, exp.Equal("userId", userID), func(authorization *model.QuoteAuthorization) (bool, error) {

		if !slices.Contains(model.ActorMatchKeys(authorization.QuoterActorID), matchKey) {
			return true, nil
		}

		return true, service.revoke(session, authorization)
	})

	if err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.RevokeForMatchKey", "Revoking QuoteAuthorizations", userID)
	}

	return nil
}

// revoke soft-deletes one stamp, then finishes its revocation (finishRevoke).  The soft delete is one
// conditional update and is safe to repeat.
func (service *QuoteAuthorization) revoke(session data.Session, authorization *model.QuoteAuthorization) error {

	const location = "service.QuoteAuthorization.revoke"

	if err := queries.QuoteAuthorizationRevoke(session.Context(), service.collection(session), authorization.QuoteAuthorizationID, time.Now().UnixMilli()); err != nil {
		return derp.Wrap(err, location, "Revoking QuoteAuthorization", authorization.QuoteAuthorizationID)
	}

	if err := service.finishRevoke(session, authorization); err != nil {

		// The row is revoked but not finished.  A later revocation of the same Stream, User, or stamp picks it
		// up again, and this task retries it with the queue's backoff until it is done.
		postcommit.Publish(session, service.queue, TaskFinishQuoteRevoke, mapof.Any{
			"hostname":             service.hostname,
			"userId":               authorization.UserID.Hex(),
			"quoteAuthorizationId": authorization.QuoteAuthorizationID.Hex(),
		}, queue.WithSignature(TaskFinishQuoteRevoke+":"+service.hostname+":"+authorization.QuoteAuthorizationID.Hex()))

		return derp.Wrap(err, location, "Finishing revocation", authorization.QuoteAuthorizationID)
	}

	return nil
}

// finishRevoke does everything a revoked stamp owes, and every step can be repeated: it uncounts the quote
// (claimed, so only once), takes a dd4b Announce out of shares, marks this server's own newsfeed copies
// revoked, evicts a cached stamp, and sends the quoter its Delete (claimed last, so only once).  It runs for a
// stamp whoever revoked it, so a revocation that failed partway is completed by any later attempt.
func (service *QuoteAuthorization) finishRevoke(session data.Session, authorization *model.QuoteAuthorization) error {

	const location = "service.QuoteAuthorization.finishRevoke"

	if err := service.setCounted(session, authorization, false); err != nil {
		return derp.Wrap(err, location, "Uncounting quote", authorization.StreamID)
	}

	// A dd4b quote's consent is its place in the shares collection, so revoking it takes the Announce out
	// (FEP-dd4b: "they can omit the quote post or remove it"), and there is no stamp to Delete
	if authorization.Kind == model.QuoteKindFEP_dd4b {
		if err := service.streamService.RemoveResponseCollectionItem(session, authorization.TargetURL, vocab.ActivityTypeAnnounce, authorization.QuoteURI); err != nil {
			return derp.Wrap(err, location, "Removing the Announce from shares", authorization.StreamID)
		}

		// RULE: This server's own readers stop seeing the quote as approved now, not when it is next verified
		if service.newsFeedService != nil {
			if err := service.newsFeedService.RevokeQuoteAnnounceForAll(session, authorization.QuoteURI, authorization.TargetURL); err != nil {
				return derp.Wrap(err, location, "Revoking local newsfeed quotes", authorization.StreamID)
			}
		}

		return service.once(session, authorization.QuoteAuthorizationID, model.QuoteFlagFinished, true, func() error { return nil })
	}

	actorURL := service.authorActorURL(authorization.UserID)
	stampURL := authorization.URL(actorURL)

	// RULE: This server's own readers stop seeing the quote as approved now.  The Delete below reaches only
	// other servers, and a copy of the stamp in the shared document cache would verify again for up to a
	// week, so it is evicted too.
	if service.newsFeedService != nil {
		if err := service.newsFeedService.RevokeQuoteAuthorizationForAll(session, stampURL); err != nil {
			return derp.Wrap(err, location, "Revoking local newsfeed quotes", authorization.StreamID)
		}
	}

	if service.activityService != nil {
		if err := service.activityService.Delete(stampURL); err != nil {
			derp.Report(derp.Wrap(err, location, "Evicting the cached stamp", stampURL))
		}
	}

	return service.once(session, authorization.QuoteAuthorizationID, model.QuoteFlagFinished, true, func() error {

		if authorization.QuoterActorID != "" {
			service.outboxService.SendQuoteAuthorizationDelete(session, actorURL, authorization.JSONLD(actorURL), authorization.QuoterActorID)
		}

		return nil
	})
}

// finishRevokes finishes every revoked stamp matching `criteria` whose revocation did not complete
func (service *QuoteAuthorization) finishRevokes(session data.Session, criteria exp.Expression) error {

	return service.rangeWhere(session, criteria.AndEqual("finished", false), func(authorization *model.QuoteAuthorization) (bool, error) {
		return true, service.finishRevoke(session, authorization)
	})
}

// FinishRevoke completes the revocation of one User's stamp, for TaskFinishQuoteRevoke.  A stamp that is
// missing, or is not revoked, has nothing to finish.
func (service *QuoteAuthorization) FinishRevoke(session data.Session, userID primitive.ObjectID, quoteAuthorizationID primitive.ObjectID) error {

	const location = "service.QuoteAuthorization.FinishRevoke"

	authorization := model.NewQuoteAuthorization()
	criteria := exp.Equal("_id", quoteAuthorizationID).AndEqual("userId", userID).AndNotEqual("deleteDate", 0)

	if err := service.collection(session).Load(criteria, &authorization); err != nil {

		if derp.IsNotFound(err) {
			return nil
		}

		return derp.Wrap(err, location, "Loading QuoteAuthorization", quoteAuthorizationID)
	}

	if err := service.finishRevoke(session, &authorization); err != nil {
		return derp.Wrap(err, location, "Finishing revocation", quoteAuthorizationID)
	}

	return nil
}

// authorActorURL returns a local User's actor URL from their ID alone, as model.User.ActivityPubURL writes it
func (service *QuoteAuthorization) authorActorURL(userID primitive.ObjectID) string {
	return service.host + "/@" + userID.Hex()
}

// DeleteByUserID removes every stamp a deleted User granted.  Nothing is sent: the account's own Delete tells
// other servers that everything it stood behind is gone.
func (service *QuoteAuthorization) DeleteByUserID(session data.Session, userID primitive.ObjectID) error {

	if err := service.collection(session).HardDelete(exp.Equal("userId", userID)); err != nil {
		return derp.Wrap(err, "service.QuoteAuthorization.DeleteByUserID", "Deleting QuoteAuthorizations", userID)
	}

	return nil
}

/******************************************
 * Helpers
 ******************************************/

// QuoteURLs returns the URLs a post quotes: FEP-044f's `quote` first, then the compatible `quoteUrl`, `quoteUri`,
// and `_misskey_quote`, then FEP-e232 `Link` tags whose `rel` names a quote.  Each appears once.
func QuoteURLs(document streams.Document) []string {

	result := make([]string, 0, 1)

	add := func(value string) {
		if (value != "") && !slices.Contains(result, value) {
			result = append(result, value)
		}
	}

	for _, property := range []string{vocab.PropertyQuote, vocab.PropertyQuoteURL, vocab.PropertyQuoteURI, vocab.PropertyMisskeyQuote} {
		add(document.Get(property).ID())
	}

	for tag := range document.Tag().Range() {

		if tag.IsString() || (tag.Type() != vocab.CoreTypeLink) {
			continue
		}

		if href := tag.Href(); (href != "") && containsQuoteRel(tag.Rel()) {
			add(href)
		}
	}

	return result
}

// containsQuoteRel returns TRUE when a Link's rel names a quote (Misskey's `_misskey_quote`, or any rel
// containing "quote")
func containsQuoteRel(rel streams.Document) bool {

	for value := range rel.Range() {
		if strings.Contains(strings.ToLower(value.String()), "quote") {
			return true
		}
	}

	return false
}
