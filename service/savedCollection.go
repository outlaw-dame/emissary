package service

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Bounds on saved Collections
const (
	SavedCollectionMaxPerUser  = 1000 // Collections one User may save; past it, a new save is refused
	SavedCollectionPageDefault = 20   // Rows in a page when the caller does not say
	SavedCollectionPageMax     = 40   // Most rows a caller may ask for in one page

	savedCollectionsCollection  = "SavedCollection"
	collectionMembersCollection = "CollectionMember"
)

// SavedCollectionRewindCooldown is how long an account's stop point is left alone after a new save rewound it.  A
// save inside that time still succeeds, and the account is already due to be read in full if nothing has read it
// since.  It exists so saving and unsaving in a loop cannot keep every read of an account a full one.
const SavedCollectionRewindCooldown = 30 * time.Minute

// SavedCollection manages the Collections (a publication's Recommends list) that Users saved
type SavedCollection struct {
	recommendationService *Recommendation
	userService           *User
	maxPerUser            atomic.Int64 // overrides SavedCollectionMaxPerUser when above zero; set only by tests

	now         func() time.Time // the clock the rewind cooldown reads; nil means time.Now.  Set only by tests
	afterUpsert func()           // runs between the write and the limit check; nil in production.  Set only by tests
	rewind      func(ctx context.Context, collection data.Collection, actorIDs []string, now int64, cooldown int64) (int64, error)
}

// NewSavedCollection returns a fully initialized SavedCollection service
func NewSavedCollection() SavedCollection {
	return SavedCollection{}
}

// SetMaxPerUser lowers the number of Collections one User may save, so tests can reach the limit without
// creating a thousand rows.  A value below one restores SavedCollectionMaxPerUser.  Production code never calls it.
func (service *SavedCollection) SetMaxPerUser(limit int) {
	service.maxPerUser.Store(int64(max(limit, 0)))
}

// maxSaves returns the number of Collections one User may save
func (service *SavedCollection) maxSaves() int64 {

	if limit := service.maxPerUser.Load(); limit > 0 {
		return min(limit, SavedCollectionMaxPerUser)
	}

	return SavedCollectionMaxPerUser
}

// Refresh updates any stateful data that is cached inside this service.
func (service *SavedCollection) Refresh(factory *Factory) {
	service.recommendationService = factory.Recommendation()
	service.userService = factory.User()
}

// Close stops any background processes controlled by this service
func (service *SavedCollection) Close() {
	// Nothing to do here.
}

// collection returns the SavedCollection collection for the provided database session
func (service *SavedCollection) collection(session data.Session) data.Collection {
	return session.Collection(savedCollectionsCollection)
}

// NormalizeCollectionID returns the canonical form of a Collection id (lowercase hex of the owner's UserID),
// or false when the value is not an ObjectID.  Everything stored or compared goes through it, so a request
// can only ever name a Collection by a plain 24-character hex string.
func NormalizeCollectionID(collectionID string) (string, bool) {

	if len(collectionID) != 24 {
		return "", false
	}

	objectID, err := primitive.ObjectIDFromHex(collectionID)

	if err != nil {
		return "", false
	}

	return objectID.Hex(), true
}

// Save records that a User saved a Collection, and reports whether this call created the row.  Saving a
// Collection the User already saved returns the existing row and does not count against the limit.  It is one
// atomic upsert, so saving from two servers at once leaves one row, and the limit holds under concurrency.
func (service *SavedCollection) Save(session data.Session, userID primitive.ObjectID, collectionID string) (model.SavedCollection, bool, error) {

	const location = "service.SavedCollection.Save"

	collectionID, ok := NormalizeCollectionID(collectionID)

	if userID.IsZero() || !ok {
		return model.SavedCollection{}, false, derp.BadRequest(location, "Invalid Collection", userID, collectionID)
	}

	// An existing row wins first, so saving again at the limit still succeeds
	existing, found, err := service.Find(session, userID, collectionID)

	if err != nil {
		return model.SavedCollection{}, false, derp.Wrap(err, location, "Looking for an existing save", userID, collectionID)
	}

	if found {
		return existing, false, nil
	}

	// RULE: Each User keeps at most SavedCollectionMaxPerUser.  The count before the write is a cheap early
	// refusal.  It cannot be the guard, because servers racing at the limit would all pass it, so the guard
	// is the count after the write: a row that took the User past the limit is removed again.
	count, err := service.collection(session).Count(exp.Equal("userId", userID))

	if err != nil {
		return model.SavedCollection{}, false, derp.Wrap(err, location, "Counting saved Collections", userID)
	}

	if count >= service.maxSaves() {
		return model.SavedCollection{}, false, errSavedCollectionLimit(location, userID)
	}

	saved, created, err := queries.UpsertSavedCollection(session.Context(), service.collection(session), userID, collectionID, time.Now().UnixMilli())

	if err != nil {
		return model.SavedCollection{}, false, derp.Wrap(err, location, "Saving Collection", userID, collectionID)
	}

	if !created {
		return saved, false, nil
	}

	if service.afterUpsert != nil {
		service.afterUpsert()
	}

	// Writers that raced past the early check each see the others' rows here, so when they overshoot together
	// they all back out.  A refused save can be repeated, and a limit that is never exceeded is the better
	// failure than one that is exceeded by the number of requests in flight.
	count, err = service.collection(session).Count(exp.Equal("userId", userID))

	if err == nil && count <= service.maxSaves() {
		service.rewindMembers(session, userID, collectionID)
		return saved, true, nil
	}

	if rollbackErr := service.collection(session).HardDelete(exp.Equal("_id", saved.SavedCollectionID).AndEqual("userId", userID)); rollbackErr != nil {
		return model.SavedCollection{}, false, derp.Wrap(rollbackErr, location, "Removing a save that passed the limit", userID, collectionID)
	}

	if err != nil {
		return model.SavedCollection{}, false, derp.Wrap(err, location, "Counting saved Collections", userID)
	}

	return model.SavedCollection{}, false, errSavedCollectionLimit(location, userID)
}

// rewindMembers makes the next read of each account in a Collection start from the account's newest post again.
// The reader keeps one stop point per account for everyone, so without this a User who saves a Collection (or
// saves it again after unsaving) would see only what the accounts post from then on, and an empty feed until
// they do.  Posts that other Users already have are saved again as no change.  It does not make any account due
// sooner, so the posts arrive with the next scheduled read and a failing server keeps its backoff.
//
// It is best effort: the save has already worked, so a failure here is reported and the save still succeeds.
// A read already under way when the save lands writes its own stop point when it finishes, so a save made in
// that moment can miss the backlog until the account posts something new.
func (service *SavedCollection) rewindMembers(session data.Session, userID primitive.ObjectID, collectionID string) {

	const location = "service.SavedCollection.rewindMembers"

	ownerID, err := primitive.ObjectIDFromHex(collectionID)

	// A service that was never given the services that read members has nothing to rewind
	if (err != nil) || (service.userService == nil) || (service.recommendationService == nil) {
		return
	}

	actorIDs, err := service.currentMembers(session, ownerID)

	if err != nil {
		derp.Report(derp.Wrap(err, location, "Reading Collection members", userID, collectionID))
		return
	}

	if len(actorIDs) == 0 {
		return
	}

	rewind := service.rewind

	if rewind == nil {
		rewind = queries.CollectionMemberRewind
	}

	now := time.Now()

	if service.now != nil {
		now = service.now()
	}

	if _, err := rewind(session.Context(), session.Collection(collectionMembersCollection), actorIDs, now.Unix(), int64(SavedCollectionRewindCooldown/time.Second)); err != nil {
		derp.Report(derp.Wrap(err, location, "Rewinding members", userID, collectionID))
	}
}

// errSavedCollectionLimit is the refusal a client can show: 422, as Mastodon answers a limit
func errSavedCollectionLimit(location string, userID primitive.ObjectID) error {
	return derp.Forbidden(location, "You have saved the most Collections allowed", derp.WithCode(http.StatusUnprocessableEntity), userID)
}

// Unsave removes a User's saved Collection, and the posts it brought to that User's feed at once.  Posts that
// something else also brought (a Following, a followed hashtag, another saved Collection) or that the User
// responded to stay.  It succeeds when there is nothing to remove, and only ever touches the named User's row
// and the named User's NewsItems.
func (service *SavedCollection) Unsave(session data.Session, userID primitive.ObjectID, collectionID string) error {

	const location = "service.SavedCollection.Unsave"

	collectionID, ok := NormalizeCollectionID(collectionID)

	if userID.IsZero() || !ok {
		return derp.BadRequest(location, "Invalid Collection", userID, collectionID)
	}

	criteria := exp.Equal("userId", userID).AndEqual("collectionId", collectionID)

	if err := service.collection(session).HardDelete(criteria); err != nil {
		return derp.Wrap(err, location, "Removing saved Collection", userID, collectionID)
	}

	// Cleaning up even when there was no row is deliberate: it finishes a removal that stopped half way
	if _, err := service.removeFromFeeds(session, []primitive.ObjectID{userID}, collectionID, nil); err != nil {
		return derp.Wrap(err, location, "Removing the Collection's posts", userID, collectionID)
	}

	return nil
}

// Find returns the User's saved row for a Collection, and whether there is one
func (service *SavedCollection) Find(session data.Session, userID primitive.ObjectID, collectionID string) (model.SavedCollection, bool, error) {

	const location = "service.SavedCollection.Find"

	collectionID, ok := NormalizeCollectionID(collectionID)

	if userID.IsZero() || !ok {
		return model.SavedCollection{}, false, nil
	}

	rows := make([]model.SavedCollection, 0, 1)
	criteria := exp.Equal("userId", userID).AndEqual("collectionId", collectionID)

	if err := service.collection(session).Query(&rows, criteria, option.MaxRows(1)); err != nil {
		return model.SavedCollection{}, false, derp.Wrap(err, location, "Querying saved Collections", userID, collectionID)
	}

	if len(rows) == 0 {
		return model.SavedCollection{}, false, nil
	}

	return rows[0], true, nil
}

// SavedAmong returns which of the provided Collection ids the User has saved.  It is one query, bounded by
// the number of ids given, and only ever reads the named User's rows, so an id someone else saved is absent.
func (service *SavedCollection) SavedAmong(session data.Session, userID primitive.ObjectID, collectionIDs []string) (map[string]bool, error) {

	const location = "service.SavedCollection.SavedAmong"

	result := make(map[string]bool, len(collectionIDs))

	if userID.IsZero() || len(collectionIDs) == 0 {
		return result, nil
	}

	ids := make([]string, 0, len(collectionIDs))

	for _, collectionID := range collectionIDs {
		if normal, ok := NormalizeCollectionID(collectionID); ok {
			ids = append(ids, normal)
		}
	}

	if len(ids) == 0 {
		return result, nil
	}

	rows := make([]model.SavedCollection, 0, len(ids))
	criteria := exp.Equal("userId", userID).And(exp.In("collectionId", ids))

	if err := service.collection(session).Query(&rows, criteria, option.MaxRows(int64(len(ids)))); err != nil {
		return nil, derp.Wrap(err, location, "Querying saved Collections", userID)
	}

	for _, row := range rows {
		result[row.CollectionID] = true
	}

	return result, nil
}

// QueryPage returns one page of a User's saved Collections, newest first, starting after maxID when it is set.
// It reads one row more than the limit, to learn whether another page follows, and returns at most limit rows.
func (service *SavedCollection) QueryPage(session data.Session, userID primitive.ObjectID, maxID primitive.ObjectID, limit int) ([]model.SavedCollection, bool, error) {

	const location = "service.SavedCollection.QueryPage"

	if userID.IsZero() {
		return []model.SavedCollection{}, false, nil
	}

	// The bounds are explicit comparisons right where the slice is sized, so the allocation below is provably small
	if limit < 1 {
		limit = SavedCollectionPageDefault
	}

	if limit > SavedCollectionPageMax {
		limit = SavedCollectionPageMax
	}

	var criteria exp.Expression = exp.Equal("userId", userID)

	if !maxID.IsZero() {
		criteria = exp.And(criteria, exp.LessThan("_id", maxID))
	}

	rows := make([]model.SavedCollection, 0, limit+1)

	if err := service.collection(session).Query(&rows, criteria, option.SortDesc("_id"), option.MaxRows(int64(limit+1))); err != nil {
		return nil, false, derp.Wrap(err, location, "Querying saved Collections", userID)
	}

	if len(rows) > limit {
		return rows[:limit], true, nil
	}

	return rows, false, nil
}

// Counts returns how many Users saved each of the provided Collections.  Ids that are not valid, or that
// nobody saved, are absent from the result.
func (service *SavedCollection) Counts(session data.Session, collectionIDs []string) (map[string]int, error) {

	ids := make([]string, 0, len(collectionIDs))

	for _, collectionID := range collectionIDs {
		if normal, ok := NormalizeCollectionID(collectionID); ok {
			ids = append(ids, normal)
		}
	}

	counts, err := queries.CountSavedCollections(session.Context(), service.collection(session), ids)

	if err != nil {
		return nil, derp.Wrap(err, "service.SavedCollection.Counts", "Counting saved Collections")
	}

	return counts, nil
}

// SavedAny returns those of the provided Collection ids that at least one User saved, in the order given.  It asks
// each id for one row, so the cost does not grow with how many Users saved a Collection, which Counts' tally does.
func (service *SavedCollection) SavedAny(session data.Session, collectionIDs []string) ([]string, error) {

	result := make([]string, 0, len(collectionIDs))

	for _, collectionID := range collectionIDs {

		collectionID, ok := NormalizeCollectionID(collectionID)

		if !ok || slices.Contains(result, collectionID) {
			continue
		}

		rows := make([]model.SavedCollection, 0, 1)

		if err := service.collection(session).Query(&rows, exp.Equal("collectionId", collectionID), option.Fields("_id"), option.MaxRows(1)); err != nil {
			return nil, derp.Wrap(err, "service.SavedCollection.SavedAny", "Querying saved Collections", collectionID)
		}

		if len(rows) > 0 {
			result = append(result, collectionID)
		}
	}

	return result, nil
}

// DeleteByUserID removes every Collection a deleted User saved
func (service *SavedCollection) DeleteByUserID(session data.Session, userID primitive.ObjectID) error {

	if userID.IsZero() {
		return nil
	}

	if err := service.collection(session).HardDelete(exp.Equal("userId", userID)); err != nil {
		return derp.Wrap(err, "service.SavedCollection.DeleteByUserID", "Deleting saved Collections", userID)
	}

	return nil
}

// DeleteByCollectionID removes every save of a Collection, for when its owner is deleted, and the posts it
// brought to the savers' feeds.  The savers are read before their rows go, because after that nothing names them.
// It reaches at most savedMemberMaxSaves savers; any past that keep their posts until the retention purge.
func (service *SavedCollection) DeleteByCollectionID(session data.Session, collectionID string) error {

	const location = "service.SavedCollection.DeleteByCollectionID"

	collectionID, ok := NormalizeCollectionID(strings.TrimSpace(collectionID))

	if !ok {
		return derp.BadRequest(location, "Invalid Collection", collectionID)
	}

	saverIDs, err := service.saversOf(session, collectionID)

	if err != nil {
		return derp.Wrap(err, location, "Reading savers", collectionID)
	}

	if _, err := service.removeFromFeeds(session, saverIDs, collectionID, nil); err != nil {
		return derp.Wrap(err, location, "Removing the Collection's posts", collectionID)
	}

	if err := service.collection(session).HardDelete(exp.Equal("collectionId", collectionID)); err != nil {
		return derp.Wrap(err, location, "Deleting saves of Collection", collectionID)
	}

	return nil
}
