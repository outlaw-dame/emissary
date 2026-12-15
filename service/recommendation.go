package service

import (
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RecommendationMaxPerOwner is the most accounts one publication's Recommends list may hold, counting rows the
// recommended account removed itself from until the owner deletes them
const RecommendationMaxPerOwner = 100

// Recommendation manages each publication's Recommends list: the other accounts it recommends to its readers.
// See AGENTS.md ("A publication's Recommends list ...") for the rules.
type Recommendation struct {
	userService                 *User
	remoteProfileService        *RemoteProfile
	savedCollectionService      *SavedCollection
	notificationService         recommendNotifier
	featureAuthorizationService *FeatureAuthorization
	outboxService               *Outbox
	actorLoader                 actorLoader                                                // Reads a recommended actor's canFeature policy when its RemoteProfile has none
	loadDocument                func(primitive.ObjectID, string) (streams.Document, error) // Dereferences a FeatureAuthorization through the owner's client stack
	appClient                   func() streams.Client                                      // Reads an account's own document, fresh, to verify that it moved
	queue                       *queue.Queue
	host                        string
	beforeMoveInsert            func() // Test seam: runs between a move's "already there?" check and its insert, so a test can lose the race.  Nil outside tests.
}

// recommendNotifier is the part of Notification that a Recommends list uses, so a test can make the notification fail
type recommendNotifier interface {
	NotifyRecommend(session data.Session, recipient *model.User, owner *model.User) error
	RetractRecommend(session data.Session, ownerID primitive.ObjectID, recipientID primitive.ObjectID) error
}

// NewRecommendation returns a fully initialized Recommendation service
func NewRecommendation() Recommendation {
	return Recommendation{}
}

/******************************************
 * Lifecycle Methods
 ******************************************/

// Refresh updates any stateful data that is cached inside this service.
func (service *Recommendation) Refresh(factory *Factory) {
	service.userService = factory.User()
	service.remoteProfileService = factory.RemoteProfile()
	service.savedCollectionService = factory.SavedCollection()
	service.notificationService = factory.Notification()
	service.featureAuthorizationService = factory.FeatureAuthorization()
	service.outboxService = factory.Outbox()
	service.queue = factory.Queue()
	service.host = factory.Host()

	activityService := factory.ActivityStream()
	service.actorLoader = activityService
	service.appClient = activityService.AppClient
	service.loadDocument = func(ownerID primitive.ObjectID, url string) (streams.Document, error) {
		return activityService.UserClient(ownerID).Load(url)
	}
}

// Close stops any background processes controlled by this service
func (service *Recommendation) Close() {
	// Nothing to do here.
}

/******************************************
 * Common Data Methods
 ******************************************/

// collection returns the Recommendation collection for the provided database session
func (service *Recommendation) collection(session data.Session) data.Collection {
	return session.Collection("Recommendation")
}

// Query returns the live Recommendations that match the provided criteria
func (service *Recommendation) Query(session data.Session, criteria exp.Expression, options ...option.Option) ([]model.Recommendation, error) {
	result := make([]model.Recommendation, 0)
	err := service.collection(session).Query(&result, notDeleted(criteria), options...)
	return result, err
}

// Count returns the number of live Recommendations that match the provided criteria
func (service *Recommendation) Count(session data.Session, criteria exp.Expression) (int64, error) {
	return service.collection(session).Count(notDeleted(criteria))
}

// Load retrieves one live Recommendation from the database
func (service *Recommendation) Load(session data.Session, criteria exp.Expression, recommendation *model.Recommendation) error {

	if err := service.collection(session).Load(notDeleted(criteria), recommendation); err != nil {
		return derp.Wrap(err, "service.Recommendation.Load", "Loading Recommendation", criteria)
	}

	return nil
}

// LoadByID loads one live row of an owner's list.  A row on anyone else's list is NotFound.
func (service *Recommendation) LoadByID(session data.Session, ownerID primitive.ObjectID, recommendationID primitive.ObjectID, recommendation *model.Recommendation) error {
	return service.Load(session, exp.Equal("_id", recommendationID).AndEqual("userId", ownerID), recommendation)
}

// LoadByActor loads the live row for one account on an owner's list
func (service *Recommendation) LoadByActor(session data.Session, ownerID primitive.ObjectID, actorID string, recommendation *model.Recommendation) error {
	return service.Load(session, exp.Equal("userId", ownerID).AndEqual("actorId", actorID), recommendation)
}

// save inserts a new Recommendation.  Rows are only ever inserted whole; every later change writes the one
// field it changes (see queries/recommendation.go).
func (service *Recommendation) save(session data.Session, recommendation *model.Recommendation, note string) error {

	const location = "service.Recommendation.save"

	if _, err := service.Schema().Validate(recommendation); err != nil {
		return derp.Wrap(err, location, "Validating Recommendation", recommendation.RecommendationID)
	}

	if err := service.collection(session).Save(recommendation, note); err != nil {
		return derp.Wrap(err, location, "Saving Recommendation", recommendation.RecommendationID)
	}

	return nil
}

// Schema returns the rosetta schema that describes a Recommendation
func (service *Recommendation) Schema() schema.Schema {
	return schema.New(model.RecommendationSchema())
}

/******************************************
 * Reading a List
 ******************************************/

// QueryByOwner returns every live row of an owner's list, in the owner's order, removed rows included
func (service *Recommendation) QueryByOwner(session data.Session, ownerID primitive.ObjectID) ([]model.Recommendation, error) {

	result, err := service.Query(session, exp.Equal("userId", ownerID), option.SortAsc("rank"))

	if err != nil {
		return nil, derp.Wrap(err, "service.Recommendation.QueryByOwner", "Querying Recommendations", ownerID)
	}

	// benpate/data takes one sort key, so ties are broken here (see "An Attachment's rank" in AGENTS.md)
	sortRecommendations(result)
	return result, nil
}

// QueryVisible returns an owner's list as the viewer may see it.  The owner sees every live row, each marked
// when the recommended account removed itself, refuses, is no longer eligible, or (for a remote account) has
// not been read yet.  Everyone else sees only the rows that are none of these.  Each row carries the name and
// avatar the database holds for its account; nothing is read from the network.
func (service *Recommendation) QueryVisible(session data.Session, ownerID primitive.ObjectID, viewerIsOwner bool) ([]model.RecommendationItem, error) {

	const location = "service.Recommendation.QueryVisible"

	rows, err := service.QueryByOwner(session, ownerID)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying Recommendations", ownerID)
	}

	actors, err := service.recommendedActors(session, rows)

	if err != nil {
		return nil, derp.Wrap(err, location, "Checking recommended accounts", ownerID)
	}

	return visibleRecommendations(rows, actors, viewerIsOwner), nil
}

// QueryRecommendingMe returns the live rows, on every publication's list, that recommend this User.  Rows the
// User removed themself from are left out, because those lists no longer include them.
func (service *Recommendation) QueryRecommendingMe(session data.Session, user *model.User) ([]model.Recommendation, error) {

	result, err := service.Query(session,
		exp.Equal("actorId", user.ActivityPubURL()).AndEqual("removedDate", 0),
		option.SortDesc("createDate"),
	)

	if err != nil {
		return nil, derp.Wrap(err, "service.Recommendation.QueryRecommendingMe", "Querying Recommendations", user.UserID)
	}

	return result, nil
}

// recommendedActor is what the database holds about one recommended account: the flags that may hide its
// row, and the name and avatar a list draws
type recommendedActor struct {
	IsOptedOut     bool
	IsNotIndexable bool
	IsIneligible   bool
	IsUnverified   bool
	Name           string
	IconURL        string
}

// recommendedActors returns what the database holds about the accounts on these rows, keyed by actor ID, with
// one query per kind of account and nothing read from the network.
//
// A local User refuses when they set NoRecommend, made their profile private, or do not let search engines index
// it (model.User.RefusesRecommendation; the last is flagged apart so the owner is told why), and is ineligible when they are
// no longer a publication, have moved, or no longer exist.  A remote account refuses when its stored profile does
// (model.RemoteProfile.RefusesRecommendation), and is unverified until its own actor document has been read
// at least once (FetchedDate), because until then its refusal, if it published one, is not known.
func (service *Recommendation) recommendedActors(session data.Session, rows []model.Recommendation) (map[string]recommendedActor, error) {

	const location = "service.Recommendation.recommendedActors"

	result := make(map[string]recommendedActor, len(rows))
	localIDs := make([]string, 0, len(rows))
	remoteIDs := make([]string, 0, len(rows))

	for _, row := range rows {
		if service.isLocal(row.ActorID) {
			localIDs = append(localIDs, row.ActorID)
			result[row.ActorID] = recommendedActor{IsIneligible: true} // RULE: A local account that cannot be found is ineligible, so a row never outlives the User it named
		} else {
			remoteIDs = append(remoteIDs, row.ActorID)
			result[row.ActorID] = recommendedActor{IsUnverified: true} // RULE: A remote account never read is not shown to others
		}
	}

	if len(localIDs) > 0 {

		users, err := service.userService.Query(session, exp.In("profileUrl", localIDs),
			option.Fields("_id", "profileUrl", "noRecommend", "isPublic", "isIndexable", "accountType", "movedTo", "displayName", "iconId"),
		)

		if err != nil {
			return nil, derp.Wrap(err, location, "Querying local Users")
		}

		for _, user := range users {
			result[user.ProfileURL] = localRecommendedActor(&user)
		}
	}

	if len(remoteIDs) > 0 {

		profiles, err := service.remoteProfileService.QueryByActorIDs(session, remoteIDs, option.Fields(recommendedProfileFields()...))

		if err != nil {
			return nil, derp.Wrap(err, location, "Querying RemoteProfiles")
		}

		for _, profile := range profiles {
			result[profile.ActorID] = remoteRecommendedActor(&profile)
		}
	}

	return result, nil
}

// recommendedProfileFields returns the RemoteProfile fields recommendedActors reads: what remoteRecommendedActor
// and RefusesRecommendation look at, and the name and avatar a list draws
func recommendedProfileFields() []string {
	return []string{"_id", "actorId", "name", "iconUrl", "fetchedDate", "discoverable", "indexable", "canFeature", "isBot", "isOptedOut", "optOutMarkers", "isUnavailable", "unavailableCode", "unavailableCount", "movedTo"}
}

// localRecommendedActor describes a local User on a Recommends list
func localRecommendedActor(user *model.User) recommendedActor {
	return recommendedActor{
		IsOptedOut:     user.NoRecommend || !user.IsPublic,
		IsNotIndexable: !user.IsIndexable,
		IsIneligible:   !user.IsPublication() || (user.MovedTo != ""), // RULE: A moved account is no longer who the list pointed at
		Name:           user.DisplayName,
		IconURL:        user.ActivityPubIconURL(),
	}
}

// remoteRecommendedActor describes a remote account on a Recommends list, from its stored profile
func remoteRecommendedActor(profile *model.RemoteProfile) recommendedActor {
	return recommendedActor{
		IsOptedOut:   profile.RefusesRecommendation(),
		IsIneligible: profile.IsGone() || (profile.MovedTo != ""), // RULE: An account that is gone or moved away is no longer who the list pointed at
		IsUnverified: profile.FetchedDate == 0,
		Name:         profile.Name,
		IconURL:      profile.IconURL,
	}
}

/******************************************
 * Changing a List
 ******************************************/

// Add puts an account on a publication's Recommends list, with an optional note.  It refuses (403) when the
// owner is not a publication, when the account refuses to be recommended, or when the account removed
// itself from this list before; it refuses (422) a new row past RecommendationMaxPerOwner.  Adding an account
// already on the list returns its row unchanged.  A local account is notified in the same transaction.
//
// Adding an account also settles FEP-7aa9 consent (see "A Recommends list federates only what was authorized" in
// AGENTS.md): a local account that consents gets a local stamp at once, and a remote account whose canFeature
// policy lets the public feature it is sent a FeatureRequest after the commit.
func (service *Recommendation) Add(session data.Session, owner *model.User, actorID string, note string) (model.Recommendation, error) {

	const location = "service.Recommendation.Add"

	result := model.NewRecommendation()

	target, err := service.resolveTarget(session, actorID)

	if err != nil {
		return result, derp.Wrap(err, location, "Resolving the recommended account")
	}

	if err := checkRecommendable(owner, target); err != nil {
		return result, derp.Wrap(err, location, "Checking the recommended account")
	}

	// RULE: An account that removed itself from this list can never be added again
	removed, err := service.removedFromList(session, owner.UserID, target.ActorID)

	if err != nil {
		return result, derp.Wrap(err, location, "Counting removed Recommendations", owner.UserID)
	}

	if removed {
		return result, derp.Forbidden(location, "This account removed itself from your Recommends list", target.ActorID)
	}

	// Idempotent: an account already on the list keeps its row
	if err := service.LoadByActor(session, owner.UserID, target.ActorID, &result); err == nil {
		return result, nil
	} else if !derp.IsNotFound(err) {
		return result, derp.Wrap(err, location, "Loading Recommendation", owner.UserID)
	}

	// RULE: A list holds at most RecommendationMaxPerOwner rows.  This is a count and then an insert, so two
	// adds on two servers at the same moment can each pass it once and the list can end one or two rows over.
	// The bound, not the exact number, is what matters: it keeps one list, and the notifications it sends,
	// from growing without limit.
	rows, err := service.QueryByOwner(session, owner.UserID)

	if err != nil {
		return result, derp.Wrap(err, location, "Querying Recommendations", owner.UserID)
	}

	if len(rows) >= RecommendationMaxPerOwner {
		return result, errRecommendationLimit(location)
	}

	return service.insertRow(session, owner, target, note, nextRecommendationRank(rows))
}

// removedFromList returns TRUE when an account removed itself from an owner's list.  Its row is kept, even after
// the owner deletes it from view (see Delete), so this counts deleted rows too.
func (service *Recommendation) removedFromList(session data.Session, ownerID primitive.ObjectID, actorID string) (bool, error) {

	removed, err := service.collection(session).Count(
		exp.Equal("userId", ownerID).AndEqual("actorId", actorID).AndGreaterThan("removedDate", 0),
	)

	return removed > 0, err
}

// insertRow writes one new row on an owner's list, at the rank and with the note given, and does everything a
// new row sets going: it settles FEP-7aa9 consent, asks a remote account for it, tells a local account it was
// recommended, and queues a read of a remote account's own document.  Add and a followed Move both end here, so
// a row always starts the same way.  The caller has already decided the row may exist (checkRecommendable, the
// removed and duplicate checks, the cap).
func (service *Recommendation) insertRow(session data.Session, owner *model.User, target recommendTarget, note string, rank int) (model.Recommendation, error) {

	const location = "service.Recommendation.insertRow"

	result := model.NewRecommendation()
	result.UserID = owner.UserID
	result.ActorID = target.ActorID
	result.Note = model.NormalizeRecommendationText(note, model.RecommendationNoteMaxLength)
	result.Rank = rank

	// Settle FEP-7aa9 consent before the insert, so the row is written whole
	if target.LocalUser != nil {
		if err := service.consentLocal(session, owner, target.LocalUser, &result); err != nil {
			return result, derp.Wrap(err, location, "Recording the local account's consent", owner.UserID)
		}
	} else {
		service.askRemote(owner, target, &result)
	}

	if err := service.save(session, &result, "Recommended"); err != nil {

		// RULE: Two requests adding the same account at once both reach this insert, and the unique index
		// refuses the second.  Inside a transaction the transaction is already aborted, so the conflict goes
		// back to the caller rather than reloading the winner.
		//
		// The local stamp was granted above because the row stores its address.  Grant is one upsert per list,
		// so a lost race shares the winner's stamp and must leave it alone.  Any other failure means no row
		// relies on the stamp, so it is taken back.
		if (target.LocalUser != nil) && result.IsFeatureAuthorized() && !derp.IsConflict(err) {
			if err := service.featureAuthorizationService.Withdraw(session, target.LocalUser.UserID, owner.ActivityPubRecommendsCollectionURL()); err != nil {
				log.Debug().Err(err).Str("owner", owner.UserID.Hex()).Msg("Could not take back the stamp for a row that was not saved")
			}
		}

		return result, derp.Wrap(err, location, "Saving Recommendation", owner.UserID)
	}

	// Ask a remote account for consent, after the commit, from the owner's actor
	if result.FeatureState == model.FeatureStatePending {
		service.outboxService.SendFeatureRequest(session, owner.ActivityPubURL(), result.FeatureRequestID, result.ActorID, owner.ActivityPubRecommendsCollectionURL())
	}

	// A new federated item may give the owner's actor its featuredCollections
	if result.IsFeatureAuthorized() {
		service.refreshOwner(session, owner.UserID)
	}

	// Tell a local account it was recommended.  The Notification is written in the caller's session, which
	// for every POST is the request's transaction, so a failed write aborts that transaction and the
	// recommendation is not saved either.  The error is returned rather than reported, so the caller learns
	// that the add failed instead of answering as if it had succeeded.
	if target.LocalUser != nil {
		if err := service.notificationService.NotifyRecommend(session, target.LocalUser, owner); err != nil {
			return result, derp.Wrap(err, location, "Notifying the recommended User", result.RecommendationID)
		}
		return result, nil
	}

	// Read the remote actor's own document, so a refusal it publishes later hides the row
	service.remoteProfileService.Queue(session, target.ActorID, model.RemoteProfileSource{
		Name:   "recommends",
		Reason: "recommended",
		Date:   time.Now().Unix(),
	})

	return result, nil
}

// Update changes the note on one row of an owner's list
func (service *Recommendation) Update(session data.Session, ownerID primitive.ObjectID, recommendationID primitive.ObjectID, note string) error {

	const location = "service.Recommendation.Update"

	recommendation := model.NewRecommendation()

	if err := service.LoadByID(session, ownerID, recommendationID, &recommendation); err != nil {
		return derp.Wrap(err, location, "Loading Recommendation", recommendationID)
	}

	note = model.NormalizeRecommendationText(note, model.RecommendationNoteMaxLength)

	if err := queries.RecommendationSetNote(session.Context(), service.collection(session), ownerID, recommendationID, note, time.Now().UnixMilli()); err != nil {
		return derp.Wrap(err, location, "Saving note", recommendationID)
	}

	return nil
}

// Sort puts an owner's list in the order named.  Rows not named keep their order, after the named ones, and an
// ID that is not on the owner's list is ignored.  Only rows whose rank changes are written.
func (service *Recommendation) Sort(session data.Session, ownerID primitive.ObjectID, recommendationIDs []primitive.ObjectID) error {

	const location = "service.Recommendation.Sort"

	rows, err := service.QueryByOwner(session, ownerID)

	if err != nil {
		return derp.Wrap(err, location, "Querying Recommendations", ownerID)
	}

	nowMillis := time.Now().UnixMilli()

	for recommendationID, rank := range reorderRecommendations(rows, recommendationIDs) {
		if err := queries.RecommendationSetRank(session.Context(), service.collection(session), ownerID, recommendationID, rank, nowMillis); err != nil {
			return derp.Wrap(err, location, "Saving rank", recommendationID)
		}
	}

	return nil
}

// Delete takes one row off an owner's list.  A row the recommended account removed itself from is
// soft-deleted, so the owner stops seeing it but Add still refuses the account; any other row is removed
// outright, so the owner may add the account again later.  This collection is deliberately not in
// Factory.Collections(), so nothing recycles those kept rows.
func (service *Recommendation) Delete(session data.Session, ownerID primitive.ObjectID, recommendationID primitive.ObjectID) error {

	const location = "service.Recommendation.Delete"

	recommendation := model.NewRecommendation()

	if err := service.LoadByID(session, ownerID, recommendationID, &recommendation); err != nil {
		return derp.Wrap(err, location, "Loading Recommendation", recommendationID)
	}

	if recommendation.IsRemoved() {
		if err := service.collection(session).Delete(&recommendation, "Deleted by owner"); err != nil {
			return derp.Wrap(err, location, "Deleting Recommendation", recommendationID)
		}
	} else if err := service.collection(session).HardDelete(exp.Equal("_id", recommendationID).AndEqual("userId", ownerID)); err != nil {
		return derp.Wrap(err, location, "Deleting Recommendation", recommendationID)
	}

	// The list no longer includes a local account, so neither does its notification
	if err := service.retractNotification(session, ownerID, recommendation.ActorID); err != nil {
		return derp.Wrap(err, location, "Retracting notification", recommendationID)
	}

	// A local account's stamp for this list is withdrawn with the row, so it no longer lists the list among the
	// Collections that feature it.  A remote account's stamp is its own server's; the item simply stops being
	// published (FEP-7aa9 makes a Remove optional).
	if recommendation.IsFeatureAuthorized() {
		service.withdrawLocalStamp(session, ownerID, &recommendation)
		service.refreshOwner(session, ownerID)
		service.reconcileOwner(session, ownerID)
	}

	return nil
}

// withdrawLocalStamp soft-deletes the stamp a LOCAL account gave an owner's list, telling nobody
func (service *Recommendation) withdrawLocalStamp(session data.Session, ownerID primitive.ObjectID, recommendation *model.Recommendation) {

	if !service.isLocal(recommendation.ActorID) || (service.featureAuthorizationService == nil) {
		return
	}

	userID, err := ParseProfileURL_UserID(uri.Hostname(service.host), recommendation.ActorID)

	if err != nil {
		return
	}

	owner := model.NewUser()
	owner.UserID = ownerID
	owner.ProfileURL = service.host + "/@" + ownerID.Hex()

	if err := service.featureAuthorizationService.Withdraw(session, userID, owner.ActivityPubRecommendsCollectionURL()); err != nil {
		derp.Report(derp.Wrap(err, "service.Recommendation.withdrawLocalStamp", "Withdrawing local FeatureAuthorization", recommendation.RecommendationID))
	}
}

// RemoveSelf takes a local User off one publication's list, at their own request.  The row is kept with its
// RemovedDate set: the owner still sees it, marked, and cannot add the User again; nobody else sees it.
// Removing oneself twice changes nothing.
func (service *Recommendation) RemoveSelf(session data.Session, user *model.User, ownerID primitive.ObjectID) error {

	const location = "service.Recommendation.RemoveSelf"

	recommendation := model.NewRecommendation()

	if err := service.LoadByActor(session, ownerID, user.ActivityPubURL(), &recommendation); err != nil {
		return derp.Wrap(err, location, "Loading Recommendation", ownerID)
	}

	if recommendation.IsRemoved() {
		return nil
	}

	now := time.Now()

	if err := queries.RecommendationMarkRemoved(session.Context(), service.collection(session), ownerID, user.ActivityPubURL(), now.Unix(), now.UnixMilli()); err != nil {
		return derp.Wrap(err, location, "Marking Recommendation removed", ownerID)
	}

	// The User left this list, so the notification that told them about it goes too
	if err := service.notificationService.RetractRecommend(session, ownerID, user.UserID); err != nil {
		return derp.Wrap(err, location, "Retracting notification", ownerID)
	}

	// The stamp this User gave the list goes with them, and the list stops federating them
	if recommendation.IsFeatureAuthorized() {
		service.withdrawLocalStamp(session, ownerID, &recommendation)
		service.refreshOwner(session, ownerID)
		service.reconcileOwner(session, ownerID)
	}

	return nil
}

// retractNotification deletes the RECOMMEND notification an owner's list sent the local account an actor ID
// names.  A remote account was never notified, and a local account that no longer exists has nothing left to
// delete, so both need nothing.
func (service *Recommendation) retractNotification(session data.Session, ownerID primitive.ObjectID, actorID string) error {

	if !service.isLocal(actorID) {
		return nil
	}

	recipientID, err := service.userService.ParseProfileURL(session, actorID)

	if err != nil {

		// A User who cannot be found holds no notification to delete
		if derp.IsNotFound(err) || derp.IsBadRequest(err) {
			return nil
		}

		return derp.Wrap(err, "service.Recommendation.retractNotification", "Finding the recommended User", ownerID)
	}

	return service.notificationService.RetractRecommend(session, ownerID, recipientID)
}

// DeleteByUserID removes a deleted User from every list: their own list, every row naming them on anyone
// else's, and every kept row of either kind.  The stamps other local Users gave their list are withdrawn, and
// every publication whose list federated them is refreshed, because it may have lost its last federated item.
func (service *Recommendation) DeleteByUserID(session data.Session, user *model.User) error {

	const location = "service.Recommendation.DeleteByUserID"

	if err := service.collection(session).HardDelete(exp.Equal("userId", user.UserID)); err != nil {
		return derp.Wrap(err, location, "Deleting the User's Recommends list", user.UserID)
	}

	// Their list is gone, so nothing relies on the stamps local Users gave it
	if service.featureAuthorizationService != nil {
		if err := service.featureAuthorizationService.WithdrawCollection(session, user.ActivityPubRecommendsCollectionURL()); err != nil {
			return derp.Wrap(err, location, "Withdrawing the stamps given to the User's Recommends list", user.UserID)
		}
	}

	actorID := user.ActivityPubURL()

	if actorID == "" {
		return nil
	}

	// Read which lists federate this User before their rows go
	authorized, err := service.Query(session, exp.Equal("actorId", actorID).AndEqual("featureState", model.FeatureStateAuthorized), option.Fields("userId"))

	if err != nil {
		return derp.Wrap(err, location, "Querying the lists that federate the User", user.UserID)
	}

	if err := service.collection(session).HardDelete(exp.Equal("actorId", actorID)); err != nil {
		return derp.Wrap(err, location, "Deleting Recommendations of the User", user.UserID)
	}

	for _, row := range authorized {
		service.refreshOwner(session, row.UserID)
		service.reconcileOwner(session, row.UserID)
	}

	return nil
}

/******************************************
 * Helpers
 ******************************************/

// recommendTarget is what Add knows about the account it is asked to recommend
type recommendTarget struct {
	ActorID   string               // The canonical actor ID that the row stores
	LocalUser *model.User          // The local User, when the actor is on this server
	Remote    *model.RemoteProfile // The stored profile of a remote actor, when it has ever been read
}

// resolveTarget finds the account an actor ID names.  An ID on this server must name a User, and the row
// stores that User's own ActivityPubURL; any other http(s) URL is a remote actor, with its stored profile when
// there is one.  Nothing is fetched from the network here: the step that resolves a handle does that first.
func (service *Recommendation) resolveTarget(session data.Session, actorID string) (recommendTarget, error) {

	const location = "service.Recommendation.resolveTarget"

	actorID = strings.TrimSpace(actorID)

	if !isActorURL(actorID) {
		return recommendTarget{}, derp.BadRequest(location, "A recommendation needs the http or https URL of an account")
	}

	if service.isLocal(actorID) {

		userID, err := service.userService.ParseProfileURL(session, actorID)

		if err != nil {
			return recommendTarget{}, derp.NotFound(location, "No account here has that address", actorID)
		}

		user := model.NewUser()

		if err := service.userService.LoadByID(session, userID, &user); err != nil {
			return recommendTarget{}, derp.Wrap(err, location, "Loading User", userID)
		}

		return recommendTarget{ActorID: user.ActivityPubURL(), LocalUser: &user}, nil
	}

	result := recommendTarget{ActorID: actorID}
	profile := model.NewRemoteProfile()

	if err := service.remoteProfileService.LoadByActorID(session, actorID, &profile); err == nil {
		result.Remote = &profile
	} else if !derp.IsNotFound(err) {
		return recommendTarget{}, derp.Wrap(err, location, "Loading RemoteProfile", actorID)
	}

	return result, nil
}

// isLocal returns TRUE when an actor ID is on this server
func (service *Recommendation) isLocal(actorID string) bool {
	return isSameServer(actorID, service.host)
}

// isSameServer returns TRUE when two URLs name the same server: the same hostname (in any case) and the same port.
// A port that is the scheme's default counts as no port.  Public hostnames never carry a port in this server's own
// URLs (see Factory.Host), so they compare as before.  A development host does carry one, and two servers on one
// machine (localhost:8080 and localhost:8081) are different servers that must not be mistaken for each other.
// A value that is not an http(s) URL with a host is on no server.
func isSameServer(first string, second string) bool {

	firstAuthority := serverAuthority(first)

	return (firstAuthority != "") && (firstAuthority == serverAuthority(second))
}

// serverAuthority returns the lower-case "hostname:port" of a URL, with the scheme's default port left off
func serverAuthority(value string) string {

	parsed, err := url.Parse(value)

	if err != nil {
		return ""
	}

	scheme := strings.ToLower(parsed.Scheme)

	if (scheme != "http") && (scheme != "https") {
		return ""
	}

	hostname := strings.ToLower(parsed.Hostname())

	if hostname == "" {
		return ""
	}

	port := parsed.Port()

	if ((scheme == "http") && (port == "80")) || ((scheme == "https") && (port == "443")) {
		port = ""
	}

	return hostname + ":" + port
}

// checkRecommendable applies the rules for who may be recommended, by whom.  It reads only what it is given.
func checkRecommendable(owner *model.User, target recommendTarget) error {

	const location = "service.checkRecommendable"

	// RULE: Only a publication keeps a Recommends list
	if !owner.IsPublication() {
		return derp.Forbidden(location, "Only a publication can recommend other accounts", owner.UserID)
	}

	// RULE: A publication does not recommend itself
	if target.ActorID == owner.ActivityPubURL() {
		return derp.BadRequest(location, "A publication cannot recommend itself")
	}

	if user := target.LocalUser; user != nil {

		if user.UserID == owner.UserID {
			return derp.BadRequest(location, "A publication cannot recommend itself")
		}

		// RULE: A User who turned off "Let publications recommend me" is never added
		if user.NoRecommend {
			return derp.Forbidden(location, "This account does not want to be recommended", user.UserID)
		}

		// RULE: A private profile is never pointed at
		if !user.IsPublic {
			return derp.Forbidden(location, "This account is not public", user.UserID)
		}

		// RULE: An account that does not let search engines index it is not listed, the same as a remote
		// account that publishes `indexable: false`.  Both are refusals of FEP-5feb's consent.
		if user.RefusesRecommendation() {
			return derp.Forbidden(location, "This account is not included in search engines, so it cannot be listed", user.UserID)
		}

		// RULE: Only publications are recommended
		if !user.IsPublication() {
			return derp.Forbidden(location, "Only publications can be recommended", user.UserID)
		}

		return nil
	}

	// RULE: A remote account that published a refusal is never added.  One never read is allowed; its profile
	// is read after the add, and a refusal found then hides the row.
	if (target.Remote != nil) && target.Remote.RefusesRecommendation() {
		return derp.Forbidden(location, "This account does not want to be recommended", target.ActorID)
	}

	return nil
}

// visibleRecommendations returns the rows the viewer may see, in order, each marked with what is known about
// its account.  A row whose account is missing from `actors` is treated as unknown and hidden from others.
func visibleRecommendations(rows []model.Recommendation, actors map[string]recommendedActor, viewerIsOwner bool) []model.RecommendationItem {

	result := make([]model.RecommendationItem, 0, len(rows))

	for _, row := range rows {

		actor, known := actors[row.ActorID]

		item := model.RecommendationItem{
			Recommendation: row,
			IsOptedOut:     actor.IsOptedOut,
			IsNotIndexable: actor.IsNotIndexable,
			IsIneligible:   actor.IsIneligible,
			IsUnverified:   actor.IsUnverified || !known,
			ActorName:      actor.Name,
			ActorIconURL:   actor.IconURL,
		}

		// RULE: Nobody but the owner ever receives a removed, refusing, ineligible, or unverified row
		if !viewerIsOwner && !item.IsVisibleToOthers() {
			continue
		}

		result = append(result, item)
	}

	return result
}

// sortRecommendations orders rows by rank, then by ID, in place
func sortRecommendations(rows []model.Recommendation) {
	slices.SortStableFunc(rows, func(a, b model.Recommendation) int {
		if a.Rank != b.Rank {
			return a.Rank - b.Rank
		}
		return strings.Compare(a.RecommendationID.Hex(), b.RecommendationID.Hex())
	})
}

// nextRecommendationRank returns the rank that puts a new row at the end of the list
func nextRecommendationRank(rows []model.Recommendation) int {

	result := 1

	for _, row := range rows {
		result = max(result, row.Rank+1)
	}

	return result
}

// reorderRecommendations returns the new rank of every row whose rank changes when the named rows (those that
// are on the list, each once) come first, in the order named, and the rest follow in their current order.
// Ranks run from 1.  `rows` must already be in their current order.
func reorderRecommendations(rows []model.Recommendation, recommendationIDs []primitive.ObjectID) map[primitive.ObjectID]int {

	current := make(map[primitive.ObjectID]int, len(rows))
	for _, row := range rows {
		current[row.RecommendationID] = row.Rank
	}

	order := make([]primitive.ObjectID, 0, len(rows))
	named := make(map[primitive.ObjectID]bool, len(recommendationIDs))

	for _, recommendationID := range recommendationIDs {
		if _, exists := current[recommendationID]; exists && !named[recommendationID] {
			named[recommendationID] = true
			order = append(order, recommendationID)
		}
	}

	for _, row := range rows {
		if !named[row.RecommendationID] {
			order = append(order, row.RecommendationID)
		}
	}

	result := make(map[primitive.ObjectID]int)

	for index, recommendationID := range order {
		if rank := index + 1; current[recommendationID] != rank {
			result[recommendationID] = rank
		}
	}

	return result
}

// isActorURL returns TRUE for an absolute http or https URL of a reasonable length
func isActorURL(value string) bool {

	if (value == "") || (len(value) > 2048) {
		return false
	}

	parsed, err := url.Parse(value)

	if err != nil {
		return false
	}

	return ((parsed.Scheme == "http") || (parsed.Scheme == "https")) && (parsed.Host != "")
}

// errRecommendationLimit refuses a new row past RecommendationMaxPerOwner
func errRecommendationLimit(location string) error {
	return derp.BadRequest(location, "A Recommends list holds at most "+strconv.Itoa(RecommendationMaxPerOwner)+" accounts", derp.WithCode(http.StatusUnprocessableEntity))
}

// IsRecommendationLimit returns TRUE if the error refused an add past RecommendationMaxPerOwner
func IsRecommendationLimit(err error) bool {
	return derp.ErrorCode(err) == http.StatusUnprocessableEntity
}
