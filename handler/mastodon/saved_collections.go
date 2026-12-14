package mastodon

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// savedCollectionEntity is one entry of Emissary's saved Collections list, and the answer to a save.  Mastodon
// has no way to save a Collection, so the shape is Emissary's own; `collection` is Mastodon's Collection entity.
type savedCollectionEntity struct {
	ID         string           `json:"id"`          // The Collection's ID (its owner's UserID)
	Saved      bool             `json:"saved"`       // Always TRUE; present so a client can reuse one type for save and unsave answers
	SavedAt    string           `json:"saved_at"`    // When this User saved it
	SavesCount int              `json:"saves_count"` // How many Users on this server saved it
	Collection collectionEntity `json:"collection"`  // The Collection, as this viewer may see it
}

// unsavedCollectionEntity is the answer to an unsave
type unsavedCollectionEntity struct {
	ID    string `json:"id"`
	Saved bool   `json:"saved"`
}

// collectionAccess says what a viewer may do with a Collection
type collectionAccess int

const (
	collectionViewable collectionAccess = iota // The viewer may see the Collection
	collectionMissing                          // There is no such Collection, or it federates nothing, or it is not the viewer's to see
	collectionBlocked                          // The Collection's owner blocks the viewer
)

// savedCollectionsMaxScan is the most saves one list request reads while looking for visible ones to fill a page
const savedCollectionsMaxScan = 200

// PostSaveCollection saves a Collection for the token's User, so they can come back to it.  Only the Collection
// is named by the path; the User is always the one the token belongs to.  A Collection can be saved only while
// the viewer could read it: a public publication's list with at least one member who consented to be featured.
// Saving it again changes nothing.  This records the User's interest only; it does not bring any member's posts
// into their feed.
func PostSaveCollection(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.PostSaveCollection"

	return func(ctx echo.Context) error {

		setSavedCollectionsHeaders(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasSaveCollectionScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		collectionID, ok := service.NormalizeCollectionID(ctx.Param("id"))

		if !ok {
			return answerCollectionNotFound(ctx)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		viewer, err := loadViewer(factory, session, auth)

		if err != nil {
			return derp.Wrap(err, location, "Loading viewer", auth.UserID)
		}

		collection, access, err := viewCollection(factory, session, auth, &viewer, collectionID, true)

		if err != nil {
			return derp.Wrap(err, location, "Loading Collection", auth.UserID, collectionID)
		}

		switch access {
		case collectionMissing:
			return answerCollectionNotFound(ctx)

		case collectionBlocked:
			return ctx.JSON(http.StatusForbidden, map[string]string{"error": "This action is not allowed"})
		}

		saved, _, err := factory.SavedCollection().Save(session, auth.UserID, collectionID)

		// RULE: Saves the User can no longer see still count toward the limit, and the list cannot show them, so
		// the User could not free the space.  At the limit, those saves are removed and the save tried once more.
		if (derp.ErrorCode(err) == http.StatusUnprocessableEntity) && !savedPrunes.recent(auth.UserID) {

			removed, pruneErr := pruneHiddenSaves(factory, session, auth, &viewer)

			if pruneErr != nil {
				return derp.Wrap(pruneErr, location, "Removing saves of hidden Collections", auth.UserID)
			}

			if removed > 0 {
				savedPrunes.forget(auth.UserID)
				saved, _, err = factory.SavedCollection().Save(session, auth.UserID, collectionID)
			} else {
				savedPrunes.remember(auth.UserID)
			}
		}

		if err != nil {

			// RULE: Saving past the limit is a refusal the client can show, not a failure
			if derp.ErrorCode(err) == http.StatusUnprocessableEntity {
				return ctx.JSON(http.StatusUnprocessableEntity, map[string]string{"error": derp.RootMessage(err)})
			}

			return derp.Wrap(err, location, "Saving Collection", auth.UserID, collectionID)
		}

		counts, err := factory.SavedCollection().Counts(session, []string{collectionID})

		if err != nil {
			return derp.Wrap(err, location, "Counting saves", collectionID)
		}

		return ctx.JSON(http.StatusOK, newSavedCollectionEntity(saved, counts[collectionID], collection))
	}
}

// PostUnsaveCollection removes the token's User's save of a Collection.  It does not look at the Collection, so
// a User can always remove a save of a list that has since gone private, been deleted, or turned them away.
// It succeeds when there was nothing to remove.
func PostUnsaveCollection(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.PostUnsaveCollection"

	return func(ctx echo.Context) error {

		setSavedCollectionsHeaders(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasSaveCollectionScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		collectionID, ok := service.NormalizeCollectionID(ctx.Param("id"))

		if !ok {
			return answerCollectionNotFound(ctx)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		if err := factory.SavedCollection().Unsave(session, auth.UserID, collectionID); err != nil {
			return derp.Wrap(err, location, "Removing saved Collection", auth.UserID, collectionID)
		}

		return ctx.JSON(http.StatusOK, unsavedCollectionEntity{ID: collectionID, Saved: false})
	}
}

// GetSavedCollections lists the Collections the token's User saved, newest save first.  `limit` (default 20,
// at most 40) and `max_id` page it, and a `Link` header with rel="next" names the next page.  `max_id` is the
// `id` of the last Collection of the previous page, as Mastodon clients page.  A save whose Collection the
// User can no longer see is left out, and the page reads on until it is full or the saves end, so an empty page
// means there are no more.  That read is bounded (savedCollectionsMaxScan rows per request); past the bound the
// page is short and the Link header still names the next one, so a client must follow the Link, not stop on a
// short page.  A `max_id` that is not one of the User's saves (for instance one they just removed) gives an
// empty page, and one that is not an id at all is ignored, as an invalid limit is.
func GetSavedCollections(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetSavedCollections"

	return func(ctx echo.Context) error {

		setSavedCollectionsHeaders(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasCollectionsScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		limit := savedCollectionsLimit(ctx.QueryParam("limit"))

		cursor, found, err := savedCollectionsCursor(factory, session, auth.UserID, ctx.QueryParam("max_id"))

		if err != nil {
			return derp.Wrap(err, location, "Reading max_id", auth.UserID)
		}

		if !found {
			return ctx.JSON(http.StatusOK, []savedCollectionEntity{})
		}

		viewer, err := loadViewer(factory, session, auth)

		if err != nil {
			return derp.Wrap(err, location, "Loading viewer", auth.UserID)
		}

		result, last, hasMore, err := readSavedCollectionsPage(factory, session, auth, &viewer, cursor, limit)

		if err != nil {
			return derp.Wrap(err, location, "Loading saved Collections", auth.UserID)
		}

		if link := savedCollectionsNextLink(factory.Host(), limit, last, hasMore); link != "" {
			ctx.Response().Header().Set("Link", link)
		}

		return ctx.JSON(http.StatusOK, result)
	}
}

/******************************************
 * Helpers
 ******************************************/

// viewCollection decides whether the viewer may see a Collection, and describes it as they would see it.  It
// is the one rule for saving and for listing, so a list can never show what a save would refuse.  The ID must
// already be normalized.  A Collection is missing when it does not exist, is not a public publication's list,
// federates no consented item, or belongs to someone else who has not made it discoverable.  The owner's
// block of the viewer is a separate answer, as GET /api/v1/collections/:id gives it.  The viewer is the User
// the auth names, loaded once by the caller (loadViewer), so many Collections cost one read of it.  With counts, local
// members also carry their post counts, which costs a query for each; list pages leave that off.
func viewCollection(factory *service.Factory, session data.Session, auth model.Authorization, viewer *model.User, collectionID string, counts bool) (collectionEntity, collectionAccess, error) {

	owner, items, found, err := loadRecommendsCollection(factory, session, collectionID)

	if err != nil {
		return collectionEntity{}, collectionMissing, derp.Wrap(err, "handler.mastodon.viewCollection", "Loading Collection", collectionID)
	}

	// RULE: The list must federate something, and an undiscoverable one is the owner's alone.  Both are "missing"
	// rather than "forbidden", so the answer does not reveal that the list exists.
	if !found || (owner.UserID.Hex() != collectionID) || (len(items) == 0) || (!owner.IsDiscoverable && (owner.UserID != auth.UserID)) {
		return collectionEntity{}, collectionMissing, nil
	}

	users := loadLocalMembers(factory, session, items)
	items, ownerBlocks, err := excludeForLoadedViewer(factory, session, viewer, &owner, items, users)

	if err != nil {
		return collectionEntity{}, collectionMissing, derp.Wrap(err, "handler.mastodon.viewCollection", "Applying the viewer's blocks", collectionID)
	}

	if ownerBlocks {
		return collectionEntity{}, collectionBlocked, nil
	}

	accounts := recommendedAccounts(factory, session, auth, items, users, counts)

	return buildCollectionEntity(factory.Host(), &owner, items, accounts), collectionViewable, nil
}

// newSavedCollectionEntity describes a saved Collection.  It reads nothing.
func newSavedCollectionEntity(saved model.SavedCollection, savesCount int, collection collectionEntity) savedCollectionEntity {
	return savedCollectionEntity{
		ID:         saved.CollectionID,
		Saved:      true,
		SavedAt:    model.MastodonDate(time.UnixMilli(saved.CreateDate)),
		SavesCount: savesCount,
		Collection: collection,
	}
}

// savedCollectionsLimit reads the "limit" parameter: the default when absent or invalid, at most the maximum
func savedCollectionsLimit(value string) int {

	limit, err := strconv.Atoi(value)

	if (err != nil) || (limit <= 0) {
		return service.SavedCollectionPageDefault
	}

	if limit > service.SavedCollectionPageMax {
		return service.SavedCollectionPageMax
	}

	return limit
}

// savedCollectionsCursor turns the "max_id" parameter into the position of that save: the row to read past.
// The parameter is a Collection id (an ObjectID in hex) of one of the User's own saves.  A value that is not
// an id is ignored, giving the first page.  An id the User has not saved has no position, so found is FALSE.
func savedCollectionsCursor(factory *service.Factory, session data.Session, userID primitive.ObjectID, value string) (primitive.ObjectID, bool, error) {

	if value == "" {
		return primitive.NilObjectID, true, nil
	}

	collectionID, ok := service.NormalizeCollectionID(value)

	if !ok {
		return primitive.NilObjectID, true, nil
	}

	// RULE: The lookup is by the token's User, so a Collection id can never place a cursor in another User's saves
	row, exists, err := factory.SavedCollection().Find(session, userID, collectionID)

	if err != nil {
		return primitive.NilObjectID, false, derp.Wrap(err, "handler.mastodon.savedCollectionsCursor", "Finding saved Collection", userID, collectionID)
	}

	return row.SavedCollectionID, exists, nil
}

// readSavedCollectionsPage reads saves after the cursor until the page has limit entries the viewer can see,
// the saves end, or savedCollectionsMaxScan rows were read.  It returns the entries, the last row it read
// (shown or not, so the next page starts after it), and whether more saves follow.
func readSavedCollectionsPage(factory *service.Factory, session data.Session, auth model.Authorization, viewer *model.User, cursor primitive.ObjectID, limit int) ([]savedCollectionEntity, model.SavedCollection, bool, error) {

	const location = "handler.mastodon.readSavedCollectionsPage"

	type visibleSave struct {
		row        model.SavedCollection
		collection collectionEntity
	}

	// The page size is clamped here, where the slice is sized, whatever the caller passed
	if limit < 1 {
		limit = service.SavedCollectionPageDefault
	}

	if limit > service.SavedCollectionPageMax {
		limit = service.SavedCollectionPageMax
	}

	visible := make([]visibleSave, 0, limit)
	scanned := 0
	last := model.SavedCollection{}
	hasMore := false

scan:
	for {
		rows, more, err := factory.SavedCollection().QueryPage(session, auth.UserID, cursor, service.SavedCollectionPageMax)

		if err != nil {
			return nil, last, false, derp.Wrap(err, location, "Querying saved Collections", auth.UserID)
		}

		for index, row := range rows {

			collection, access, err := viewCollection(factory, session, auth, viewer, row.CollectionID, false)

			if err != nil {
				return nil, last, false, derp.Wrap(err, location, "Loading Collection", auth.UserID, row.CollectionID)
			}

			scanned++
			last = row

			if access == collectionViewable {
				visible = append(visible, visibleSave{row: row, collection: collection})
			}

			if (len(visible) >= limit) || (scanned >= savedCollectionsMaxScan) {
				hasMore = more || (index < len(rows)-1)
				break scan
			}
		}

		if !more || (len(rows) == 0) {
			break
		}

		cursor = rows[len(rows)-1].SavedCollectionID
	}

	counts := make(map[string]int)

	if len(visible) > 0 {
		ids := make([]string, 0, len(visible))

		for _, save := range visible {
			ids = append(ids, save.row.CollectionID)
		}

		var err error
		counts, err = factory.SavedCollection().Counts(session, ids)

		if err != nil {
			return nil, last, false, derp.Wrap(err, location, "Counting saves")
		}
	}

	result := make([]savedCollectionEntity, 0, len(visible))

	for _, save := range visible {
		result = append(result, newSavedCollectionEntity(save.row, counts[save.row.CollectionID], save.collection))
	}

	return result, last, hasMore, nil
}

// savedPrunes remembers Users whose last prune found nothing to remove, so a User at the limit who keeps
// asking does not make the server read every one of their saves each time.
var savedPrunes = newPruneMemo(time.Minute, 10000)

// pruneMemo is a bounded, expiring set of User ids.  It is kept per process, which is enough: the worst a
// missed entry costs is one more prune.
type pruneMemo struct {
	mutex   sync.Mutex
	entries map[primitive.ObjectID]time.Time
	ttl     time.Duration
	size    int
	now     func() time.Time
}

func newPruneMemo(ttl time.Duration, size int) *pruneMemo {
	return &pruneMemo{entries: make(map[primitive.ObjectID]time.Time), ttl: ttl, size: size, now: time.Now}
}

// recent returns true when a prune for this User found nothing within the last ttl
func (memo *pruneMemo) recent(userID primitive.ObjectID) bool {

	memo.mutex.Lock()
	defer memo.mutex.Unlock()

	at, found := memo.entries[userID]

	if !found {
		return false
	}

	if memo.now().Sub(at) >= memo.ttl {
		delete(memo.entries, userID)
		return false
	}

	return true
}

// remember notes that a prune for this User just found nothing.  At the size limit, expired entries are
// dropped first, and then an arbitrary one, so the memo cannot grow without bound.
func (memo *pruneMemo) remember(userID primitive.ObjectID) {

	memo.mutex.Lock()
	defer memo.mutex.Unlock()

	now := memo.now()

	if _, found := memo.entries[userID]; !found && len(memo.entries) >= memo.size {

		for key, at := range memo.entries {
			if now.Sub(at) >= memo.ttl {
				delete(memo.entries, key)
			}
		}

		for key := range memo.entries {
			if len(memo.entries) < memo.size {
				break
			}
			delete(memo.entries, key)
		}
	}

	memo.entries[userID] = now
}

// forget clears the note for this User, because a prune freed space
func (memo *pruneMemo) forget(userID primitive.ObjectID) {
	memo.mutex.Lock()
	defer memo.mutex.Unlock()
	delete(memo.entries, userID)
}

// pruneHiddenSaves removes the User's saves of Collections they can no longer see (gone, emptied, made private,
// or whose owner blocks them), and returns how many it removed.  It is run only when a new save hits the limit.
// A Collection that comes back later can be saved again.
func pruneHiddenSaves(factory *service.Factory, session data.Session, auth model.Authorization, viewer *model.User) (int, error) {

	const location = "handler.mastodon.pruneHiddenSaves"

	removed := 0
	cursor := primitive.NilObjectID

	for {
		rows, more, err := factory.SavedCollection().QueryPage(session, auth.UserID, cursor, service.SavedCollectionPageMax)

		if err != nil {
			return removed, derp.Wrap(err, location, "Querying saved Collections", auth.UserID)
		}

		for _, row := range rows {

			_, access, err := viewCollection(factory, session, auth, viewer, row.CollectionID, false)

			if err != nil {
				return removed, derp.Wrap(err, location, "Loading Collection", auth.UserID, row.CollectionID)
			}

			if access == collectionViewable {
				continue
			}

			if err := factory.SavedCollection().Unsave(session, auth.UserID, row.CollectionID); err != nil {
				return removed, derp.Wrap(err, location, "Removing saved Collection", auth.UserID, row.CollectionID)
			}

			removed++
		}

		if !more || (len(rows) == 0) {
			return removed, nil
		}

		cursor = rows[len(rows)-1].SavedCollectionID
	}
}

// loadViewer loads the User a token belongs to, once for a request
func loadViewer(factory *service.Factory, session data.Session, auth model.Authorization) (model.User, error) {

	viewer := model.NewUser()

	if err := factory.User().LoadByID(session, auth.UserID, &viewer); err != nil {
		return model.User{}, derp.Wrap(err, "handler.mastodon.loadViewer", "Loading viewer", auth.UserID)
	}

	return viewer, nil
}

// savedCollectionsNextLink returns the Link header value that names the next page, or "" when there is none.
// The cursor is the Collection id of the last save the page read, shown or not, which is the `id` a client
// reads off the last entry when that entry is the last one read.
func savedCollectionsNextLink(origin string, limit int, last model.SavedCollection, hasMore bool) string {

	if !hasMore || (last.CollectionID == "") {
		return ""
	}

	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	query.Set("max_id", last.CollectionID)

	return "<" + strings.TrimSuffix(origin, "/") + "/api/v1/emissary/saved_collections?" + query.Encode() + `>; rel="next"`
}

// setSavedCollectionsHeaders sets CORS, as the other suggestions routes do, and keeps every answer out of
// shared caches, because each one belongs to a single User
func setSavedCollectionsHeaders(ctx echo.Context) {
	setSuggestionsCORS(ctx)
	ctx.Response().Header().Set("Cache-Control", "private, no-store")
}

// answerCollectionNotFound answers 404 in Mastodon's JSON error shape
func answerCollectionNotFound(ctx echo.Context) error {
	return ctx.JSON(http.StatusNotFound, map[string]string{"error": "Record not found"})
}

// hasSaveCollectionScope returns TRUE when the token carries `write` or `write:collections`
func hasSaveCollectionScope(scopes []string) bool {

	for _, scope := range scopes {
		if (scope == "write") || (scope == "write:collections") {
			return true
		}
	}

	return false
}
