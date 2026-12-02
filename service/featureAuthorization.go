package service

import (
	"crypto/sha256"
	"encoding/hex"
	"net/url"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// FeatureAuthorization answers FEP-7aa9 FeatureRequests for local Users, and keeps the "stamps" (FeatureAuthorization
// records) that prove a User consented to being featured in a collection.  See "A local User's consent to be
// featured is IsDiscoverable, answered at once" in AGENTS.md.
type FeatureAuthorization struct {
	outboxService         *Outbox
	notificationService   *Notification
	recommendationService *Recommendation
	ruleService           *Rule
	host                  string
}

// FeatureAuthorizationMaxPerOrigin is the most live stamps one User keeps for requesters on any one origin.  A
// FeatureRequest past it is Rejected, so one server cannot mint stamps (or notifications) without limit by asking
// for collection after collection.
const FeatureAuthorizationMaxPerOrigin = 50

// FeaturedInMaxItems is the most stamps the FeaturedIn list draws
const FeaturedInMaxItems = 50

// featureAuthorizationPageSize is how many live stamps one page of a scan reads
const featureAuthorizationPageSize = 100

// featureAuthorizationMaxPages bounds a scan of one User's live stamps
const featureAuthorizationMaxPages = 1000

// NewFeatureAuthorization returns a fully initialized FeatureAuthorization service
func NewFeatureAuthorization() FeatureAuthorization {
	return FeatureAuthorization{}
}

/******************************************
 * Lifecycle Methods
 ******************************************/

// Refresh updates any stateful data that is cached inside this service.
func (service *FeatureAuthorization) Refresh(factory *Factory) {
	service.outboxService = factory.Outbox()
	service.notificationService = factory.Notification()
	service.recommendationService = factory.Recommendation()
	service.ruleService = factory.Rule()
	service.host = factory.Host()
}

// Close stops any background processes controlled by this service
func (service *FeatureAuthorization) Close() {
	// Nothing to do here.
}

/******************************************
 * Common Data Methods
 ******************************************/

// collection returns the FeatureAuthorization collection for the provided database session
func (service *FeatureAuthorization) collection(session data.Session) data.Collection {
	return session.Collection("FeatureAuthorization")
}

// LoadLive loads one live (not revoked) stamp that a User granted
func (service *FeatureAuthorization) LoadLive(session data.Session, userID primitive.ObjectID, featureAuthorizationID primitive.ObjectID, result *model.FeatureAuthorization) error {

	criteria := exp.Equal("_id", featureAuthorizationID).AndEqual("userId", userID).AndEqual("deleteDate", 0)

	if err := service.collection(session).Load(criteria, result); err != nil {
		return derp.Wrap(err, "service.FeatureAuthorization.LoadLive", "Loading FeatureAuthorization", featureAuthorizationID)
	}

	return nil
}

// QueryLivePage returns one page of the live stamps a User granted, newest first (by _id).  A zero `beforeID`
// starts at the newest; otherwise the page holds only stamps older than it.  Paging by _id always moves forward,
// whatever happens to the rows already read.
func (service *FeatureAuthorization) QueryLivePage(session data.Session, userID primitive.ObjectID, beforeID primitive.ObjectID, maxRows int) ([]model.FeatureAuthorization, error) {

	result := make([]model.FeatureAuthorization, 0, maxRows)
	criteria := exp.Equal("userId", userID).AndEqual("deleteDate", 0)

	if !beforeID.IsZero() {
		criteria = criteria.AndLessThan("_id", beforeID)
	}

	if err := service.collection(session).Query(&result, criteria, option.SortDesc("_id"), option.MaxRows(int64(maxRows))); err != nil {
		return nil, derp.Wrap(err, "service.FeatureAuthorization.QueryLivePage", "Querying FeatureAuthorizations", userID)
	}

	return result, nil
}

// rangeLive calls `fn` for every live stamp a User granted, newest first, one page at a time, until `fn` returns
// FALSE or no stamp is left.  Each page starts below the last _id read, so it always progresses, and the number
// of pages is bounded.
func (service *FeatureAuthorization) rangeLive(session data.Session, userID primitive.ObjectID, fn func(*model.FeatureAuthorization) (bool, error)) error {

	const location = "service.FeatureAuthorization.rangeLive"

	beforeID := primitive.NilObjectID

	for range featureAuthorizationMaxPages {

		page, err := service.QueryLivePage(session, userID, beforeID, featureAuthorizationPageSize)

		if err != nil {
			return derp.Wrap(err, location, "Querying FeatureAuthorizations", userID)
		}

		for index := range page {
			next, err := fn(&page[index])

			if err != nil {
				return derp.Wrap(err, location, "Processing FeatureAuthorization", page[index].FeatureAuthorizationID)
			}

			if !next {
				return nil
			}
		}

		if len(page) < featureAuthorizationPageSize {
			return nil
		}

		beforeID = page[len(page)-1].FeatureAuthorizationID
	}

	derp.Report(derp.Internal(location, "Stopped scanning FeatureAuthorizations after the page limit", userID))
	return nil
}

// QueryFeaturedIn returns the newest live stamps a User granted to Collections on other servers, at most
// `maxRows`, and whether more exist.  Stamps for this server's Recommends lists are left out: the User sees those
// under "Recommending you".
func (service *FeatureAuthorization) QueryFeaturedIn(session data.Session, userID primitive.ObjectID, maxRows int) ([]model.FeatureAuthorization, bool, error) {

	result := make([]model.FeatureAuthorization, 0, maxRows)
	hasMore := false

	err := service.rangeLive(session, userID, func(authorization *model.FeatureAuthorization) (bool, error) {

		if service.IsLocalRecommends(authorization.CollectionID) {
			return true, nil
		}

		if len(result) >= maxRows {
			hasMore = true
			return false, nil
		}

		result = append(result, *authorization)
		return true, nil
	})

	if err != nil {
		return nil, false, derp.Wrap(err, "service.FeatureAuthorization.QueryFeaturedIn", "Querying FeatureAuthorizations", userID)
	}

	return result, hasMore, nil
}

// Grant returns the User's live stamp for a collection and requester, creating it when there is none, and reports
// whether this call created it.  It is one atomic upsert, so a repeated or concurrent request for the same
// collection from the same requester returns the same stamp, and only one caller sees it created.
func (service *FeatureAuthorization) Grant(session data.Session, user *model.User, collectionID string, requesterActorID string, requestID string) (model.FeatureAuthorization, bool, error) {

	result, inserted, err := queries.UpsertFeatureAuthorization(session.Context(), service.collection(session), user.UserID, collectionID, requesterActorID, requestID, time.Now().UnixMilli())

	if err != nil {
		return result, false, derp.Wrap(err, "service.FeatureAuthorization.Grant", "Granting FeatureAuthorization", user.UserID)
	}

	return result, inserted, nil
}

// IsServable returns TRUE while the User still consents to the stamp being shown: they are public and
// discoverable, and, for a Recommends list on this server, they have not turned off "Let publications recommend
// me".  The stamp's URL answers 404 otherwise, so a stamp that a revocation missed (one minted on another server
// at the same moment the User withdrew) never verifies.
func (service *FeatureAuthorization) IsServable(user *model.User, authorization *model.FeatureAuthorization) bool {

	if !decideFeatureRequest(user, false) {
		return false
	}

	if user.NoRecommend && service.IsLocalRecommends(authorization.CollectionID) {
		return false
	}

	return true
}

// BlocksActor returns TRUE when a User's rules (or this server's) block an actor
func (service *FeatureAuthorization) BlocksActor(session data.Session, user *model.User, actorID string) (bool, error) {

	if service.ruleService == nil {
		return false, nil
	}

	disposition, err := service.ruleService.DispositionForKeys(session, user.UserID, model.ActorMatchKeys(actorID), time.Now().Unix())

	if err != nil {
		return false, derp.Wrap(err, "service.FeatureAuthorization.BlocksActor", "Checking block rules", user.UserID)
	}

	return disposition.IsBlocked(), nil
}

/******************************************
 * Receiving a FeatureRequest
 ******************************************/

// featureRequest is what this server reads from an inbound FeatureRequest
type featureRequest struct {
	ID               string // The request's own id, which the Accept or Reject names as its object
	RequesterActorID string // The signed actor that sent it
	CollectionID     string // The FeaturedCollection (instrument)
}

// parseFeatureRequest binds an inbound FeatureRequest to the User whose inbox received it and to the actor that
// signed it.  The object must be this User's actor, and the collection must be on the signing actor's own origin:
// an actor may ask only for its own server's collections, so nobody can obtain a stamp naming another server's
// collection.  activitypub.ReceiveRequest has already bound the request's id to that origin.
func parseFeatureRequest(user *model.User, activity streams.Document) (featureRequest, error) {

	const location = "service.parseFeatureRequest"

	result := featureRequest{
		ID:               activity.ID(),
		RequesterActorID: activity.ActorID(),
		CollectionID:     activity.Instrument().ID(),
	}

	if result.ID == "" {
		return result, derp.BadRequest(location, "FeatureRequest must have an id")
	}

	if result.RequesterActorID == "" {
		return result, derp.BadRequest(location, "FeatureRequest must have an actor")
	}

	// RULE: The request names the User whose inbox received it
	if activity.Object().ID() != user.ActivityPubURL() {
		return result, derp.Validation("FeatureRequest object does not match the User who owns this inbox", derp.WithLocation(location))
	}

	// RULE: The collection is on the signing actor's own origin
	if (result.CollectionID == "") || !isActorURL(result.CollectionID) || !sameOrigin(result.CollectionID, result.RequesterActorID) {
		return result, derp.Forbidden(location, "FeatureRequest instrument must be a collection on the requesting actor's origin", result.RequesterActorID)
	}

	return result, nil
}

// decideFeatureRequest is the whole consent rule for a local User: a public User who turned on IsDiscoverable
// accepts, from anyone they have not blocked; everyone else refuses.  `blocked` matters only for a local
// Recommends list (consentLocal): a remote requester the User blocked never reaches ReceiveRequest, because the
// inbox's rule gate refuses its FeatureRequest first.  IsDiscoverable is exactly what the User's
// actor publishes as interactionPolicy.canFeature (model.User.InteractionPolicyJSONLD), so the answer always
// matches the published policy.  Emissary has no manual approval, so there is no third answer.
func decideFeatureRequest(user *model.User, blocked bool) bool {
	return user.IsPublic && user.IsDiscoverable && !blocked
}

// ReceiveRequest answers a FeatureRequest delivered to a local User's inbox: Accept, with the URL of a stamp, or
// Reject.  The answer is queued post-commit, addressed to the requesting actor alone.  A request that creates a
// stamp notifies the User (FEATURE); a repeated request is answered with the same stamp and notifies nobody.
//
// The inbox's rule gate has already refused a requester the User blocked, so there is no block to check here.
func (service *FeatureAuthorization) ReceiveRequest(session data.Session, user *model.User, activity streams.Document) error {

	const location = "service.FeatureAuthorization.ReceiveRequest"

	request, err := parseFeatureRequest(user, activity)

	if err != nil {
		return derp.Wrap(err, location, "Reading FeatureRequest")
	}

	if !decideFeatureRequest(user, false) {
		service.outboxService.SendFeatureReject(session, user.ActivityPubURL(), request.ID, request.RequesterActorID)
		return nil
	}

	// RULE: One origin holds at most FeatureAuthorizationMaxPerOrigin live stamps of this User.  This is a count
	// and then an upsert, so two requests on two servers at the same moment can each pass it once and the origin
	// can end one or two over.  The bound, not the exact number, is what matters.  A request for a stamp the
	// origin already holds is still answered with it.
	underCap, err := service.underOriginCap(session, user, request)

	if err != nil {
		return derp.Wrap(err, location, "Counting FeatureAuthorizations", user.UserID)
	}

	if !underCap {
		service.outboxService.SendFeatureReject(session, user.ActivityPubURL(), request.ID, request.RequesterActorID)
		return nil
	}

	authorization, inserted, err := service.Grant(session, user, request.CollectionID, request.RequesterActorID, request.ID)

	if err != nil {
		return derp.Wrap(err, location, "Granting FeatureAuthorization", user.UserID)
	}

	service.outboxService.SendFeatureAccept(session, user.ActivityPubURL(), request.ID, authorization.URL(user.ActivityPubURL()), request.RequesterActorID)

	if !inserted {
		return nil
	}

	// A failed notification does not undo the consent
	if err := service.notificationService.NotifyFeature(session, user, activity, request.CollectionID); err != nil {
		derp.Report(derp.Wrap(err, location, "Notifying the featured User", user.UserID))
	}

	return nil
}

// underOriginCap returns TRUE when a request may be granted under FeatureAuthorizationMaxPerOrigin: its origin
// holds fewer live stamps than the cap, or already holds the stamp this request asks for
func (service *FeatureAuthorization) underOriginCap(session data.Session, user *model.User, request featureRequest) (bool, error) {

	const location = "service.FeatureAuthorization.underOriginCap"

	origin := uri.Host(request.RequesterActorID)

	count, err := queries.CountLiveFeatureAuthorizationsByOrigin(session.Context(), service.collection(session), user.UserID, origin)

	if err != nil {
		return false, derp.Wrap(err, location, "Counting FeatureAuthorizations", user.UserID)
	}

	if count < FeatureAuthorizationMaxPerOrigin {
		return true, nil
	}

	existing := model.NewFeatureAuthorization()
	criteria := exp.Equal("userId", user.UserID).
		AndEqual("collectionId", request.CollectionID).
		AndEqual("requesterActorId", request.RequesterActorID).
		AndEqual("deleteDate", 0)

	if err := service.collection(session).Load(criteria, &existing); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, location, "Loading FeatureAuthorization", user.UserID)
	}

	return true, nil
}

/******************************************
 * Revoking
 ******************************************/

// RemoveSelf revokes one stamp the User granted, at their own request.  A stamp for a collection on another
// server is answered with a Delete of the stamp, sent to the collection's owner; a stamp for a local Recommends
// list takes the User off that list as remove-recommendation-self does.  Revoking a stamp that is already revoked
// is NotFound.
func (service *FeatureAuthorization) RemoveSelf(session data.Session, user *model.User, featureAuthorizationID primitive.ObjectID) error {

	const location = "service.FeatureAuthorization.RemoveSelf"

	authorization := model.NewFeatureAuthorization()

	if err := service.LoadLive(session, user.UserID, featureAuthorizationID, &authorization); err != nil {
		return derp.Wrap(err, location, "Loading FeatureAuthorization", featureAuthorizationID)
	}

	if err := service.revoke(session, user, &authorization, true); err != nil {
		return derp.Wrap(err, location, "Revoking FeatureAuthorization", featureAuthorizationID)
	}

	return nil
}

// RevokeAll revokes every live stamp a User granted, because they no longer consent (they turned off
// IsDiscoverable, or made their profile private).  Each remote collection's owner is sent its own Delete, as its
// own post-commit task.  A local Recommends list keeps the User on its Qwerty profile under the usual rules, and
// stops federating them.
func (service *FeatureAuthorization) RevokeAll(session data.Session, user *model.User) error {
	return service.revokeMany(session, user, false)
}

// RevokeLocal revokes the stamps a User granted to this server's Recommends lists, because they turned off "Let
// publications recommend me", which governs only those lists.  Each list keeps the row, hidden by the usual rule,
// and stops federating it.
func (service *FeatureAuthorization) RevokeLocal(session data.Session, user *model.User) error {
	return service.revokeMany(session, user, true)
}

// revokeMany revokes every live stamp of a User, or only those for this server's Recommends lists.  It pages
// through every live stamp, however many there are, rather than stopping at the first page.
func (service *FeatureAuthorization) revokeMany(session data.Session, user *model.User, localOnly bool) error {

	err := service.rangeLive(session, user.UserID, func(authorization *model.FeatureAuthorization) (bool, error) {

		if localOnly && !service.IsLocalRecommends(authorization.CollectionID) {
			return true, nil
		}

		if err := service.revoke(session, user, authorization, false); err != nil {
			return false, derp.Wrap(err, "service.FeatureAuthorization.revokeMany", "Revoking FeatureAuthorization", authorization.FeatureAuthorizationID)
		}

		return true, nil
	})

	if err != nil {
		return derp.Wrap(err, "service.FeatureAuthorization.revokeMany", "Revoking FeatureAuthorizations", user.UserID)
	}

	return nil
}

// revoke soft-deletes one stamp and tells whoever relies on it.  The soft delete is one conditional update, and
// only the call that made it tells anyone, so two servers revoking the same stamp send one Delete.
// `removeSelf` says whether the User asked to leave this one collection (TRUE), or withdrew consent everywhere.
func (service *FeatureAuthorization) revoke(session data.Session, user *model.User, authorization *model.FeatureAuthorization, removeSelf bool) error {

	const location = "service.FeatureAuthorization.revoke"

	revoked, err := queries.FeatureAuthorizationRevoke(session.Context(), service.collection(session), user.UserID, authorization.FeatureAuthorizationID, time.Now().UnixMilli())

	if err != nil {
		return derp.Wrap(err, location, "Revoking FeatureAuthorization", authorization.FeatureAuthorizationID)
	}

	if !revoked {
		return nil
	}

	authorizationURL := authorization.URL(user.ActivityPubURL())

	// A Recommends list on this server is changed directly, never through the network
	if ownerID, isLocal := service.localRecommendsOwner(authorization.CollectionID); isLocal {

		if removeSelf {
			return service.recommendationService.RemoveFeaturedSelf(session, user, ownerID, authorizationURL)
		}

		return service.recommendationService.ClearLocalFeature(session, user, ownerID, authorizationURL)
	}

	if authorization.RequesterActorID == "" {
		log.Debug().Str("featureAuthorization", authorizationURL).Msg("Revoked a FeatureAuthorization with no requester to tell")
		return nil
	}

	service.outboxService.SendFeatureAuthorizationDelete(session, user.ActivityPubURL(), authorization.JSONLD(user.ActivityPubURL()), authorization.RequesterActorID)
	return nil
}

// IsLocalRecommends returns TRUE when a collection id names a Recommends list on this server.  The User sees those
// lists under "Recommending you", so pages listing the other Collections that feature them leave these out.
func (service *FeatureAuthorization) IsLocalRecommends(collectionID string) bool {
	_, isLocal := service.localRecommendsOwner(collectionID)
	return isLocal
}

// localRecommendsOwner returns the owner of a Recommends list on this server, when a collection id names one
func (service *FeatureAuthorization) localRecommendsOwner(collectionID string) (primitive.ObjectID, bool) {
	return parseRecommendsCollectionURL(service.host, collectionID)
}

// Withdraw soft-deletes a User's live stamp for one collection without telling anyone.  It serves a LOCAL
// Recommends list that the User left, or whose owner dropped them, where the row already says so.
func (service *FeatureAuthorization) Withdraw(session data.Session, userID primitive.ObjectID, collectionID string) error {

	nowMillis := time.Now().UnixMilli()

	if err := queries.RawUpdate(session.Context(), service.collection(session),
		exp.Equal("userId", userID).AndEqual("collectionId", collectionID).AndEqual("deleteDate", 0),
		bson.M{"$set": bson.M{"deleteDate": nowMillis, "updateDate": nowMillis}},
	); err != nil {
		return derp.Wrap(err, "service.FeatureAuthorization.Withdraw", "Withdrawing FeatureAuthorization", userID)
	}

	return nil
}

// WithdrawCollection soft-deletes every live stamp, from any User, for one collection, without telling anyone.  It
// serves a LOCAL Recommends list whose publication was deleted: the list is gone, so nothing relies on them.
func (service *FeatureAuthorization) WithdrawCollection(session data.Session, collectionID string) error {

	if collectionID == "" {
		return nil
	}

	nowMillis := time.Now().UnixMilli()

	if err := queries.RawUpdate(session.Context(), service.collection(session),
		exp.Equal("collectionId", collectionID).AndEqual("deleteDate", 0),
		bson.M{"$set": bson.M{"deleteDate": nowMillis, "updateDate": nowMillis}},
	); err != nil {
		return derp.Wrap(err, "service.FeatureAuthorization.WithdrawCollection", "Withdrawing FeatureAuthorizations", collectionID)
	}

	return nil
}

// DeleteByUserID removes every stamp a deleted User granted.  Nothing is sent: the account's own Delete tells
// other servers that everything it stood behind is gone.
func (service *FeatureAuthorization) DeleteByUserID(session data.Session, userID primitive.ObjectID) error {

	if err := service.collection(session).HardDelete(exp.Equal("userId", userID)); err != nil {
		return derp.Wrap(err, "service.FeatureAuthorization.DeleteByUserID", "Deleting FeatureAuthorizations", userID)
	}

	return nil
}

/******************************************
 * Helpers
 ******************************************/

// parseRecommendsCollectionURL returns the UserID of the publication whose Recommends FeaturedCollection the URL
// names, when it is on this server (`host`, with its scheme): {host}/@{userId}/pub/featuredCollections/recommends
func parseRecommendsCollectionURL(host string, collectionID string) (primitive.ObjectID, bool) {

	if (host == "") || (uri.Host(collectionID) == "") || (uri.Host(collectionID) != uri.Host(host)) {
		return primitive.NilObjectID, false
	}

	parsed, err := url.Parse(collectionID)

	if (err != nil) || (parsed.RawQuery != "") || (parsed.Fragment != "") {
		return primitive.NilObjectID, false
	}

	userHex, rest, found := strings.Cut(strings.TrimPrefix(parsed.Path, "/@"), "/")

	if !found || !strings.HasPrefix(parsed.Path, "/@") || (rest != "pub/featuredCollections/"+model.FeaturedCollectionRecommends) {
		return primitive.NilObjectID, false
	}

	userID, err := primitive.ObjectIDFromHex(userHex)

	if err != nil {
		return primitive.NilObjectID, false
	}

	return userID, true
}

// sameOrigin returns TRUE when two http(s) URLs share a scheme, host, and port.  A value with no host matches nothing.
func sameOrigin(first string, second string) bool {

	firstHost := uri.Host(first)

	if (firstHost == "") || (firstHost != uri.Host(second)) {
		return false
	}

	// uri.Host leaves out the scheme, and an http URL is not the same origin as an https one
	return strings.EqualFold(urlScheme(first), urlScheme(second))
}

// urlScheme returns a URL's scheme, or "" when it cannot be parsed
func urlScheme(value string) string {

	parsed, err := url.Parse(value)

	if err != nil {
		return ""
	}

	return parsed.Scheme
}

// shortHash returns a short, stable, URL-safe digest of a value, for activity ids derived from another id
func shortHash(value string) string {
	digest := sha256.Sum256([]byte(value))
	return hex.EncodeToString(digest[:8])
}

// featureActivityContext is the @context of the FEP-7aa9 activities this server sends.  It matches the stamp's own
// @context (model.FeatureAuthorization.JSONLD), because the Delete that revokes a stamp embeds it without its
// own context, and interactingObject and interactionTarget are GoToSocial terms.
func featureActivityContext() []any {
	return []any{vocab.ContextTypeActivityStreams, vocab.ContextTypeGoToSocial, model.ContextFeaturedCollections}
}
