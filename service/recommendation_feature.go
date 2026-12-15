package service

import (
	"slices"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskVerifyFeatureAuthorization dereferences the FeatureAuthorization that a remote account's Accept names, and
// records it on the Recommends row when it verifies.  The inbox queues it, because an inbox handler never fetches
// from another server (handler/AGENTS.md).
const TaskVerifyFeatureAuthorization = "VerifyFeatureAuthorization"

// Publishing a Recommends list as an FEP-7aa9 FeaturedCollection, and asking each account for consent.  See "A
// Recommends list federates only what was authorized" in AGENTS.md.

/******************************************
 * Asking for consent, when a row is added
 ******************************************/

// consentLocal decides, for a local account, what a FeatureRequest from this list would be answered with, and
// records it on the new row: a local stamp (and AUTHORIZED) when the account consents, REFUSED when it does not.
// A local account that blocked the owner refuses, as a remote one's inbox would refuse the owner's request.
// Nothing is sent over the network.
func (service *Recommendation) consentLocal(session data.Session, owner *model.User, target *model.User, row *model.Recommendation) error {

	const location = "service.Recommendation.consentLocal"

	blocked, err := service.featureAuthorizationService.BlocksActor(session, target, owner.ActivityPubURL())

	if err != nil {
		return derp.Wrap(err, location, "Checking the local account's rules", target.UserID)
	}

	if !decideFeatureRequest(target, blocked) {
		row.FeatureState = model.FeatureStateRefused
		return nil
	}

	authorization, _, err := service.featureAuthorizationService.Grant(session, target, owner.ActivityPubRecommendsCollectionURL(), owner.ActivityPubURL(), "")

	if err != nil {
		return derp.Wrap(err, location, "Granting a local FeatureAuthorization", target.UserID)
	}

	row.FeatureState = model.FeatureStateAuthorized
	row.FeatureAuthorization = authorization.URL(target.ActivityPubURL())
	return nil
}

// askRemote decides whether to ask a remote account for consent, from the canFeature policy it publishes, and
// records the decision on the new row.  Only a policy that lets the public feature it automatically is asked
// (PENDING, with a new request id); a policy naming only itself is REFUSED without asking; and no policy at all
// is missing consent (FEP-7aa9), so the row is never asked and never federated.  The stored RemoteProfile is read
// first; an account never read is loaded through the client stack, from the cache when it can be.
func (service *Recommendation) askRemote(owner *model.User, target recommendTarget, row *model.Recommendation) {

	policy := model.FeaturePolicyNone

	switch {

	case (target.Remote != nil) && (target.Remote.CanFeature != nil):
		policy = model.FeaturePolicyOther
		if *target.Remote.CanFeature {
			policy = model.FeaturePolicyPublic
		}

	case service.actorLoader != nil:
		actor, err := service.actorLoader.GetActor(target.ActorID)

		if err != nil {
			log.Debug().Err(err).Str("actor", target.ActorID).Msg("Could not read the canFeature policy of a recommended account")
			return
		}

		// RULE: The policy read must be the recommended actor's own
		if actor.ID() != target.ActorID {
			return
		}

		policy = model.FeaturePolicyOf(actor)
	}

	switch policy {

	case model.FeaturePolicyPublic:
		row.FeatureState = model.FeatureStatePending
		row.FeatureRequestID = owner.ActivityPubFeatureRequestURL(primitive.NewObjectID().Hex())

	case model.FeaturePolicySelfOnly:
		row.FeatureState = model.FeatureStateRefused
	}
}

/******************************************
 * The published collection
 ******************************************/

// FeaturedItems returns the rows of an owner's list that may be federated, as FeaturedItems, in the owner's order:
// rows anyone may see (not removed, not refusing) whose account authorized this list.  Never a row without an
// authorization.
func (service *Recommendation) FeaturedItems(session data.Session, owner *model.User) ([]model.FeaturedItem, error) {

	if !owner.IsPublication() {
		return []model.FeaturedItem{}, nil
	}

	rows, err := service.QueryVisible(session, owner.UserID, false)

	if err != nil {
		return nil, derp.Wrap(err, "service.Recommendation.FeaturedItems", "Querying Recommendations", owner.UserID)
	}

	return featuredItems(owner.ActivityPubRecommendsCollectionURL(), rows), nil
}

// featuredItems turns visible rows into FeaturedItems, keeping only the authorized ones
func featuredItems(collectionURL string, rows []model.RecommendationItem) []model.FeaturedItem {

	rows = authorizedMembers(rows)
	result := make([]model.FeaturedItem, 0, len(rows))

	for _, row := range rows {

		result = append(result, model.FeaturedItem{
			ID:                   collectionURL + "#" + row.RecommendationID.Hex(),
			FeaturedObject:       row.ActorID,
			FeatureAuthorization: row.FeatureAuthorization,
			Published:            row.CreateDate,
		})

		if len(result) >= model.FeaturedCollectionMaxItems {
			break
		}
	}

	return result
}

// HasFeaturedItems returns TRUE when an owner's list has at least one item it may federate
func (service *Recommendation) HasFeaturedItems(session data.Session, owner *model.User) (bool, error) {

	if !owner.IsPublication() {
		return false, nil
	}

	items, err := service.FeaturedItems(session, owner)

	if err != nil {
		return false, derp.Wrap(err, "service.Recommendation.HasFeaturedItems", "Querying featured items", owner.UserID)
	}

	return len(items) > 0, nil
}

// refreshOwner recomputes the owner's actor document after the set of federated items may have changed, and
// federates one Update when that changed the actor (it gains or loses featuredCollections)
func (service *Recommendation) refreshOwner(session data.Session, ownerID primitive.ObjectID) {

	if service.userService == nil {
		return
	}

	if err := service.userService.RefreshProfileFingerprint(session, ownerID); err != nil {
		derp.Report(derp.Wrap(err, "service.Recommendation.refreshOwner", "Refreshing the owner's actor", ownerID))
	}
}

// reconcileOwner queues, after the transaction commits, the removal of an account's posts from the feeds of
// everyone who saved this owner's Collection.  Every path that takes an account off the list, or ends its consent,
// calls it.  The task works from the list as it is when it runs and is signed per Collection, so a burst of
// changes costs one run, and it does nothing at all when nobody saved the Collection.
func (service *Recommendation) reconcileOwner(session data.Session, ownerID primitive.ObjectID) {

	postcommit.Publish(session, service.queue, TaskSavedCollectionReconcile, mapof.Any{
		"hostname":     service.hostname(),
		"collectionId": ownerID.Hex(),
	}, queue.WithSignature(collectionReconcileSignature(service.hostname(), ownerID.Hex())))
}

// recommendationReconcileMaxOwners bounds how many lists one change to an account fans out to.  An account
// is on a handful of lists; a bound keeps one odd account from queueing without limit.
const recommendationReconcileMaxOwners = 500

// ReconcileOwnerIfSaved queues the removal of an account's posts from the feeds of everyone who saved this owner's
// Collection, but only when someone did.  The owner went private, moved, or stopped being a publication, so
// the Collection carries nobody.  The check is one indexed count, which is why the paths that run on every
// profile save use this and not reconcileOwner.  A failure is reported and nothing is queued: the change that
// called this must not fail for it, and the Index task's rotating check repairs what was missed.
func (service *Recommendation) ReconcileOwnerIfSaved(session data.Session, ownerID primitive.ObjectID) {
	service.reconcileSaved(session, []primitive.ObjectID{ownerID})
}

// featuringOwners returns the owners of the lists whose row for this account is AUTHORIZED, the only rows a
// Collection carries.  It is bounded, because an account is on a handful of lists.
func (service *Recommendation) featuringOwners(session data.Session, actorID string) ([]primitive.ObjectID, error) {

	rows, err := service.Query(session,
		exp.Equal("actorId", actorID).AndEqual("featureState", model.FeatureStateAuthorized),
		option.Fields("userId"), option.MaxRows(recommendationReconcileMaxOwners))

	if err != nil {
		return nil, derp.Wrap(err, "service.Recommendation.featuringOwners", "Querying the lists that carry the account", actorID)
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(rows))

	for _, row := range rows {
		ownerIDs = append(ownerIDs, row.UserID)
	}

	return ownerIDs, nil
}

// ReconcileFeaturing does the same for every list that carries this account.  The account opted out, stopped
// being eligible, moved, or went away, so it may no longer be carried.  It queues a reconcile for each of the
// lists that carry it which someone saved.
func (service *Recommendation) ReconcileFeaturing(session data.Session, actorID string) {

	if actorID == "" {
		return
	}

	ownerIDs, err := service.featuringOwners(session, actorID)

	if err != nil {
		derp.Report(err)
		return
	}

	service.reconcileSaved(session, ownerIDs)
}

// RefreshFeaturing recomputes the actor of every owner whose list carries this account, once the account's own
// record changed what lists may show of it (for example it turned search indexing on or off, so the row is
// listed or hidden at once).  Rows are judged when read, so nothing stored needs correcting; only the owner's
// `featuredCollections` can be stale, and the fingerprint comparison sends an Update only to an owner whose
// actor really changed.  A failure is reported and changes nothing else.
func (service *Recommendation) RefreshFeaturing(session data.Session, actorID string) {

	if actorID == "" {
		return
	}

	ownerIDs, err := service.featuringOwners(session, actorID)

	if err != nil {
		derp.Report(err)
		return
	}

	for _, ownerID := range ownerIDs {
		service.refreshOwner(session, ownerID)
	}
}

// reconcileSaved queues one reconcile for each of these owners whose Collection someone saved
func (service *Recommendation) reconcileSaved(session data.Session, ownerIDs []primitive.ObjectID) {

	const location = "service.Recommendation.reconcileSaved"

	if len(ownerIDs) == 0 {
		return
	}

	collectionIDs := make([]string, 0, len(ownerIDs))

	for _, ownerID := range ownerIDs {
		collectionIDs = append(collectionIDs, ownerID.Hex())
	}

	// Without the saved Collections service (a test wiring) nothing can say who saved, so queue them all
	saved := collectionIDs

	if service.savedCollectionService != nil {

		var err error
		saved, err = service.savedCollectionService.SavedAny(session, collectionIDs)

		if err != nil {
			derp.Report(derp.Wrap(err, location, "Checking who saved the lists"))
			return
		}
	}

	for _, collectionID := range saved {

		if ownerID, err := primitive.ObjectIDFromHex(collectionID); err == nil {
			service.reconcileOwner(session, ownerID)
		}
	}
}

/******************************************
 * Answers from remote accounts
 ******************************************/

// loadByFeatureRequest loads the live row of an owner's list that sent a FeatureRequest
func (service *Recommendation) loadByFeatureRequest(session data.Session, ownerID primitive.ObjectID, requestID string, row *model.Recommendation) error {
	return service.Load(session, exp.Equal("userId", ownerID).AndEqual("featureRequestId", requestID), row)
}

// IsFeatureRequestID returns TRUE when a URL names a FeatureRequest this owner's list sent.  The inbox uses it
// to recognize an Accept or Reject of one without loading the object it names.
func IsFeatureRequestID(owner *model.User, objectID string) bool {
	prefix := owner.ActivityPubFeatureRequestURL("")
	return (len(objectID) > len(prefix)) && (objectID[:len(prefix)] == prefix)
}

// ReceiveFeatureAccept handles an Accept of one of this owner's FeatureRequests.  It is matched by the request's
// id AND the actor that signed the Accept, which must be the actor that was asked; anything else is ignored.  The
// authorization the Accept names (its result) must be on that actor's own origin, and is then dereferenced and
// verified by a post-commit task, never inside the inbox request.
func (service *Recommendation) ReceiveFeatureAccept(session data.Session, owner *model.User, activity streams.Document) error {

	const location = "service.Recommendation.ReceiveFeatureAccept"

	requestID := activity.Object().ID()
	signer := activity.ActorID()
	resultURL := activity.Result().ID()

	row := model.NewRecommendation()

	if err := service.loadByFeatureRequest(session, owner.UserID, requestID, &row); err != nil {

		if derp.IsNotFound(err) {
			log.Debug().Str("request", requestID).Msg("Ignoring an Accept of a FeatureRequest this list no longer holds")
			return nil
		}

		return derp.Wrap(err, location, "Loading Recommendation", owner.UserID)
	}

	switch checkFeatureAccept(row, signer, resultURL) {

	case featureAcceptIgnore:
		log.Debug().Str("request", requestID).Str("signer", signer).Msg("Ignoring an Accept of a FeatureRequest")
		return nil

	case featureAcceptRefuse:
		derp.Report(derp.Forbidden(location, "Accept of a FeatureRequest names no authorization on the actor's origin", requestID))
		return nil
	}

	postcommit.Publish(session, service.queue, TaskVerifyFeatureAuthorization, mapof.Any{
		"hostname":         service.hostname(),
		"userId":           owner.UserID.Hex(),
		"requestId":        requestID,
		"actorId":          signer,
		"authorizationUrl": resultURL,
	})

	return nil
}

// The three outcomes of checking an Accept against the row that sent the request
const (
	featureAcceptVerify = iota // Dereference and verify the authorization it names
	featureAcceptIgnore        // Change nothing, quietly: not the asked actor, or already answered
	featureAcceptRefuse        // Change nothing, and report: the asked actor named an authorization off its origin
)

// checkFeatureAccept decides what an Accept of a row's FeatureRequest may do.  It reads only what it is given.
func checkFeatureAccept(row model.Recommendation, signer string, resultURL string) int {

	// RULE: Only the account that was asked may consent
	if (signer == "") || (row.ActorID != signer) {
		return featureAcceptIgnore
	}

	// RULE: An answer that arrives again, or after the row was decided, changes nothing
	if (row.FeatureState != model.FeatureStatePending) || row.IsRemoved() {
		return featureAcceptIgnore
	}

	// RULE: The authorization is hosted on the consenting actor's own server
	if !isActorURL(resultURL) || !sameOrigin(resultURL, signer) {
		return featureAcceptRefuse
	}

	return featureAcceptVerify
}

// VerifyFeatureAuthorization is the post-commit half of an Accept: it dereferences the authorization through the
// owner's client stack, checks it (verifyFeatureAuthorization), and records it on the row with one conditional
// update that matches the request id and the asked actor.  A document that does not verify is refused
// (Forbidden) and changes nothing.
func (service *Recommendation) VerifyFeatureAuthorization(session data.Session, ownerID primitive.ObjectID, requestID string, actorID string, authorizationURL string) error {

	const location = "service.Recommendation.VerifyFeatureAuthorization"

	owner := model.NewUser()

	if err := service.userService.LoadByID(session, ownerID, &owner); err != nil {
		return derp.Wrap(err, location, "Loading owner", ownerID)
	}

	if service.loadDocument == nil {
		return derp.Internal(location, "No document loader")
	}

	document, err := service.loadDocument(ownerID, authorizationURL)

	if err != nil {
		return derp.Wrap(err, location, "Loading FeatureAuthorization", authorizationURL)
	}

	if err := verifyFeatureAuthorization(document, authorizationURL, owner.ActivityPubRecommendsCollectionURL(), actorID); err != nil {
		return derp.Wrap(err, location, "Verifying FeatureAuthorization", authorizationURL)
	}

	changed, err := queries.RecommendationSetFeatureAuthorized(session.Context(), service.collection(session), ownerID, requestID, actorID, authorizationURL, time.Now().UnixMilli())

	if err != nil {
		return derp.Wrap(err, location, "Recording FeatureAuthorization", ownerID)
	}

	if changed {
		service.refreshOwner(session, ownerID)
	}

	return nil
}

// verifyFeatureAuthorization checks a dereferenced FeatureAuthorization as FEP-7aa9 requires: it is the document
// asked for, its type is FeatureAuthorization, it names this collection (interactingObject) and the actor
// (interactionTarget), and it is hosted on the actor's own origin.  Every refusal is Forbidden.
func verifyFeatureAuthorization(document streams.Document, authorizationURL string, collectionURL string, actorID string) error {

	const location = "service.verifyFeatureAuthorization"

	if document.ID() != authorizationURL {
		return derp.Forbidden(location, "FeatureAuthorization id does not match its URL", authorizationURL)
	}

	if !slices.Contains(document.Types(), model.ObjectTypeFeatureAuthorization) {
		return derp.Forbidden(location, "Document is not a FeatureAuthorization", authorizationURL)
	}

	if document.Get(model.PropertyInteractingObject).ID() != collectionURL {
		return derp.Forbidden(location, "FeatureAuthorization names another collection", authorizationURL)
	}

	if document.Get(model.PropertyInteractionTarget).ID() != actorID {
		return derp.Forbidden(location, "FeatureAuthorization names another actor", authorizationURL)
	}

	if !sameOrigin(authorizationURL, actorID) {
		return derp.Forbidden(location, "FeatureAuthorization is not hosted on the actor's origin", authorizationURL)
	}

	return nil
}

// ReceiveFeatureReject handles a Reject of one of this owner's FeatureRequests: the row becomes REFUSED, with one
// conditional update that matches the request id and the actor that signed the Reject, so nobody else can decline
// for the account
func (service *Recommendation) ReceiveFeatureReject(session data.Session, owner *model.User, activity streams.Document) error {

	if _, err := queries.RecommendationSetFeatureRefused(session.Context(), service.collection(session), owner.UserID, activity.Object().ID(), activity.ActorID(), time.Now().UnixMilli()); err != nil {
		return derp.Wrap(err, "service.Recommendation.ReceiveFeatureReject", "Recording Reject", owner.UserID)
	}

	return nil
}

// IsFeatureRevocation returns TRUE when a Delete names a FeatureAuthorization held by a row of this owner's list:
// either its object is an embedded FeatureAuthorization, or its id is an authorization a row holds.  Nothing is
// loaded.
func (service *Recommendation) IsFeatureRevocation(session data.Session, owner *model.User, activity streams.Document) (bool, error) {

	object := activity.Object()

	if object.IsMap() && slices.Contains(object.Types(), model.ObjectTypeFeatureAuthorization) {
		return true, nil
	}

	authorizationURL := object.ID()

	if authorizationURL == "" {
		return false, nil
	}

	count, err := service.collection(session).Count(exp.Equal("userId", owner.UserID).AndEqual("featureAuthorization", authorizationURL).AndEqual("deleteDate", 0))

	if err != nil {
		return false, derp.Wrap(err, "service.Recommendation.IsFeatureRevocation", "Counting Recommendations", owner.UserID)
	}

	return count > 0, nil
}

// ReceiveFeatureRevocation handles a Delete of a FeatureAuthorization: the account withdrew its consent to this
// owner's list.  Only the account the authorization names (interactionTarget), signing the Delete itself, may
// revoke it, and only an authorization on its own origin.  The row loses its authorization and is marked removed,
// as if the account had removed itself, so it is never federated again and can never be added again.
func (service *Recommendation) ReceiveFeatureRevocation(session data.Session, owner *model.User, activity streams.Document) error {

	const location = "service.Recommendation.ReceiveFeatureRevocation"

	signer := activity.ActorID()
	object := activity.Object()
	authorizationURL := object.ID()

	// RULE: An embedded authorization must name the signer as the account it authorized
	if object.IsMap() {
		if target := object.Get(model.PropertyInteractionTarget).ID(); target != signer {
			log.Debug().Str("authorization", authorizationURL).Str("signer", signer).Msg("Ignoring a Delete of a FeatureAuthorization for another actor")
			return nil
		}
	}

	// RULE: An actor revokes only authorizations on its own origin
	if !sameOrigin(authorizationURL, signer) {
		log.Debug().Str("authorization", authorizationURL).Str("signer", signer).Msg("Ignoring a Delete of a FeatureAuthorization on another origin")
		return nil
	}

	// The update matches the signer as the row's account, so nobody else can revoke for it
	now := time.Now()
	changed, err := queries.RecommendationRevokeFeature(session.Context(), service.collection(session), owner.UserID, signer, authorizationURL, now.Unix(), now.UnixMilli())

	if err != nil {
		return derp.Wrap(err, location, "Revoking FeatureAuthorization", owner.UserID)
	}

	if changed {
		service.refreshOwner(session, owner.UserID)
		service.reconcileOwner(session, owner.UserID)
	}

	return nil
}

/******************************************
 * Local accounts revoking their stamps
 ******************************************/

// RemoveFeaturedSelf takes a local account off an owner's list because it revoked the stamp it gave that list
// (remove-feature-self): the row is marked removed, as remove-recommendation-self does
func (service *Recommendation) RemoveFeaturedSelf(session data.Session, user *model.User, ownerID primitive.ObjectID, authorizationURL string) error {

	now := time.Now()

	changed, err := queries.RecommendationRevokeFeature(session.Context(), service.collection(session), ownerID, user.ActivityPubURL(), authorizationURL, now.Unix(), now.UnixMilli())

	if err != nil {
		return derp.Wrap(err, "service.Recommendation.RemoveFeaturedSelf", "Removing self", ownerID)
	}

	if changed {
		service.refreshOwner(session, ownerID)
		service.reconcileOwner(session, ownerID)
	}

	return nil
}

// ClearLocalFeature stops federating a local account on an owner's list because it no longer consents anywhere
// (it turned off IsDiscoverable, went private, or turned off "Let publications recommend me").  The row stays on
// the Qwerty profile under the usual rules.
func (service *Recommendation) ClearLocalFeature(session data.Session, user *model.User, ownerID primitive.ObjectID, authorizationURL string) error {

	changed, err := queries.RecommendationClearFeature(session.Context(), service.collection(session), ownerID, user.ActivityPubURL(), authorizationURL, time.Now().UnixMilli())

	if err != nil {
		return derp.Wrap(err, "service.Recommendation.ClearLocalFeature", "Clearing local FeatureAuthorization", ownerID)
	}

	if changed {
		service.refreshOwner(session, ownerID)
		service.reconcileOwner(session, ownerID)
	}

	return nil
}

// hostname returns this domain's bare hostname, for task arguments
func (service *Recommendation) hostname() string {
	return uri.Hostname(service.host)
}
