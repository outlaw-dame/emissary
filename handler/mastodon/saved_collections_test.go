package mastodon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestHasSaveCollectionScope lets only a token that may write save or unsave: a read-only token cannot
func TestHasSaveCollectionScope(t *testing.T) {

	require.True(t, hasSaveCollectionScope([]string{"write"}))
	require.True(t, hasSaveCollectionScope([]string{"read", "write:collections"}))

	require.False(t, hasSaveCollectionScope(nil))
	require.False(t, hasSaveCollectionScope([]string{"read"}))
	require.False(t, hasSaveCollectionScope([]string{"read:collections", "follow", "push"}))
	require.False(t, hasSaveCollectionScope([]string{"write:accounts", "write:statuses"}))
}

// TestSavedCollections_ScopeChecks refuses a read-only token on a save with 403, and a write-only token on the
// list, and a token with no User with 422
func TestSavedCollections_ScopeChecks(t *testing.T) {

	userID := primitive.NewObjectID()

	_, err := checkSuggestionsAuthorization(model.Authorization{UserID: userID, Scope: "read read:collections"}, hasSaveCollectionScope)
	require.Equal(t, http.StatusForbidden, derp.ErrorCode(err))

	_, err = checkSuggestionsAuthorization(model.Authorization{UserID: userID, Scope: "write"}, hasCollectionsScope)
	require.Equal(t, http.StatusForbidden, derp.ErrorCode(err))

	_, err = checkSuggestionsAuthorization(model.Authorization{Scope: "write"}, hasSaveCollectionScope)
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	auth, err := checkSuggestionsAuthorization(model.Authorization{UserID: userID, Scope: "write:collections"}, hasSaveCollectionScope)
	require.NoError(t, err)
	require.Equal(t, userID, auth.UserID)
}

// TestSavedCollections_RefusedWithoutBearer answers 401 before the (nil) server is read, with the private
// cache header set, for all three routes
func TestSavedCollections_RefusedWithoutBearer(t *testing.T) {

	for _, test := range []struct {
		method  string
		handler func() echo.HandlerFunc
	}{
		{http.MethodPost, func() echo.HandlerFunc { return PostSaveCollection(nil) }},
		{http.MethodPost, func() echo.HandlerFunc { return PostUnsaveCollection(nil) }},
		{http.MethodGet, func() echo.HandlerFunc { return GetSavedCollections(nil) }},
	} {

		e := echo.New()
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(test.method, "/x", nil)
		request.Header.Set("Authorization", "Basic abc")

		require.NoError(t, test.handler()(e.NewContext(request, recorder)))
		require.Equal(t, http.StatusUnauthorized, recorder.Code)
		require.JSONEq(t, `{"error":"The access token is invalid"}`, recorder.Body.String())
		require.Equal(t, "private, no-store", recorder.Header().Get("Cache-Control"))
	}
}

// TestSavedCollectionsLimit defaults when absent or invalid, and never exceeds the page maximum
func TestSavedCollectionsLimit(t *testing.T) {

	require.Equal(t, service.SavedCollectionPageDefault, savedCollectionsLimit(""))
	require.Equal(t, service.SavedCollectionPageDefault, savedCollectionsLimit("abc"))
	require.Equal(t, service.SavedCollectionPageDefault, savedCollectionsLimit("0"))
	require.Equal(t, service.SavedCollectionPageDefault, savedCollectionsLimit("-5"))
	require.Equal(t, 7, savedCollectionsLimit("7"))
	require.Equal(t, service.SavedCollectionPageMax, savedCollectionsLimit("40"))
	require.Equal(t, service.SavedCollectionPageMax, savedCollectionsLimit("41"))
	require.Equal(t, service.SavedCollectionPageMax, savedCollectionsLimit("999999999"))
	require.Equal(t, service.SavedCollectionPageDefault, savedCollectionsLimit("99999999999999999999"))
}

// TestSavedCollectionsMaxID accepts only a 24-character ObjectID in hex, and ignores everything else
func TestSavedCollectionsMaxID(t *testing.T) {

	id := primitive.NewObjectID()

	require.Equal(t, id, savedCollectionsMaxID(id.Hex()))
	require.Equal(t, id, savedCollectionsMaxID(strings.ToUpper(id.Hex())))

	for _, value := range []string{"", "abc", id.Hex() + "0", "zzzzzzzzzzzzzzzzzzzzzzzz", "$gt", "{\"$gt\":\"\"}", " " + id.Hex()[1:]} {
		require.True(t, savedCollectionsMaxID(value).IsZero(), value)
	}
}

// TestSavedCollectionsNextLink names the last row read as the cursor, and says nothing on the last page
func TestSavedCollectionsNextLink(t *testing.T) {

	first := model.SavedCollection{SavedCollectionID: primitive.NewObjectID()}
	last := model.SavedCollection{SavedCollectionID: primitive.NewObjectID()}
	rows := []model.SavedCollection{first, last}

	link := savedCollectionsNextLink("https://social.example/", 20, rows, true)
	require.Equal(t, `<https://social.example/api/v1/emissary/saved_collections?limit=20&max_id=`+last.SavedCollectionID.Hex()+`>; rel="next"`, link)

	require.Empty(t, savedCollectionsNextLink("https://social.example", 20, rows, false))
	require.Empty(t, savedCollectionsNextLink("https://social.example", 20, nil, true))
}

// TestNewSavedCollectionEntity carries the save's own values, and the shape clients read
func TestNewSavedCollectionEntity(t *testing.T) {

	owner := primitive.NewObjectID().Hex()
	saved := model.SavedCollection{CollectionID: owner, CreateDate: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC).UnixMilli()}

	entity := newSavedCollectionEntity(saved, 3, collectionEntity{ID: owner})

	require.Equal(t, owner, entity.ID)
	require.True(t, entity.Saved)
	require.Equal(t, 3, entity.SavesCount)
	require.Equal(t, "2026-01-02T03:04:05.000Z", entity.SavedAt)
	require.Equal(t, owner, entity.Collection.ID)
}
