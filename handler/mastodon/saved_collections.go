package mastodon

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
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

		collection, access, err := viewCollection(factory, session, auth, collectionID, true)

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
// at most 40) and `max_id` page it, and a `Link` header with rel="next" names the next page.  A save whose
// Collection the User can no longer see is left out of the page, but still counts toward the cursor, so paging
// never stalls on it.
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
		maxID := savedCollectionsMaxID(ctx.QueryParam("max_id"))

		rows, hasMore, err := factory.SavedCollection().QueryPage(session, auth.UserID, maxID, limit)

		if err != nil {
			return derp.Wrap(err, location, "Loading saved Collections", auth.UserID)
		}

		viewable := make(map[string]collectionEntity, len(rows))
		viewableIDs := make([]string, 0, len(rows))

		for _, row := range rows {

			collection, access, err := viewCollection(factory, session, auth, row.CollectionID, false)

			if err != nil {
				return derp.Wrap(err, location, "Loading Collection", auth.UserID, row.CollectionID)
			}

			if access == collectionViewable {
				viewable[row.CollectionID] = collection
				viewableIDs = append(viewableIDs, row.CollectionID)
			}
		}

		counts, err := factory.SavedCollection().Counts(session, viewableIDs)

		if err != nil {
			return derp.Wrap(err, location, "Counting saves")
		}

		result := make([]savedCollectionEntity, 0, len(rows))

		for _, row := range rows {
			if collection, exists := viewable[row.CollectionID]; exists {
				result = append(result, newSavedCollectionEntity(row, counts[row.CollectionID], collection))
			}
		}

		if link := savedCollectionsNextLink(factory.Host(), limit, rows, hasMore); link != "" {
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
// block of the viewer is a separate answer, as GET /api/v1/collections/:id gives it.  With counts, local
// members also carry their post counts, which costs a query for each; list pages leave that off.
func viewCollection(factory *service.Factory, session data.Session, auth model.Authorization, collectionID string, counts bool) (collectionEntity, collectionAccess, error) {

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
	items, ownerBlocks, err := excludeForViewer(factory, session, auth, &owner, items, users)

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

	return min(limit, service.SavedCollectionPageMax)
}

// savedCollectionsMaxID reads the "max_id" parameter, which must be an ObjectID in hex.  Anything else is
// ignored, as an invalid limit is, so the client gets the first page.
func savedCollectionsMaxID(value string) primitive.ObjectID {

	if len(value) != 24 {
		return primitive.NilObjectID
	}

	maxID, err := primitive.ObjectIDFromHex(value)

	if err != nil {
		return primitive.NilObjectID
	}

	return maxID
}

// savedCollectionsNextLink returns the Link header value that names the next page, or "" when there is none.
// The cursor is the last row the page read, shown or not, so rows that were left out cannot hold paging back.
func savedCollectionsNextLink(origin string, limit int, rows []model.SavedCollection, hasMore bool) string {

	if !hasMore || (len(rows) == 0) {
		return ""
	}

	query := url.Values{}
	query.Set("limit", strconv.Itoa(limit))
	query.Set("max_id", rows[len(rows)-1].SavedCollectionID.Hex())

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
