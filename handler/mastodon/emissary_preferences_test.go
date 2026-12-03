package mastodon

import (
	"bytes"
	"crypto/rand"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// preferencesMiddlewareTest records what the update_credentials middleware did, and what the route behind it
// (standing in for toot-echo's handler, which parses the body the same way) received
type preferencesMiddlewareTest struct {
	authorizeError error
	saveError      error

	authorized int
	saved      []preferencesUpdate

	reached      bool
	parsedBefore bool   // The multipart body was already parsed when the route was reached
	body         []byte // A form or JSON body, as the route read it
	file         []byte // The `avatar` file, as the route read it
	displayName  string // `display_name`, as the route read it
}

// serve runs one request through the middleware and the stand-in route
func (test *preferencesMiddlewareTest) serve(t *testing.T, request *http.Request) {

	userID := primitive.NewObjectID()

	authorize := func(*http.Request) (model.Authorization, error) {
		test.authorized++
		if test.authorizeError != nil {
			return model.Authorization{}, test.authorizeError
		}
		return model.Authorization{UserID: userID}, nil
	}

	save := func(_ *http.Request, auth model.Authorization, update preferencesUpdate) error {
		require.Equal(t, userID, auth.UserID)
		test.saved = append(test.saved, update)
		return test.saveError
	}

	e := echo.New()
	e.Use(updateCredentialsPreferences(authorize, save))

	e.PATCH(updateCredentialsRoute, func(ctx echo.Context) error {

		test.reached = true
		request := ctx.Request()

		if isMultipart(request) {

			test.parsedBefore = (request.MultipartForm != nil)

			// toot-echo's bindBody parses exactly so
			require.NoError(t, request.ParseMultipartForm(32<<20))
			test.displayName = request.MultipartForm.Value["display_name"][0]

			if files := request.MultipartForm.File["avatar"]; len(files) > 0 {
				file, err := files[0].Open()
				require.NoError(t, err)
				test.file, err = io.ReadAll(file)
				require.NoError(t, err)
				require.NoError(t, file.Close())
			}

			return ctx.NoContent(http.StatusOK)
		}

		body, err := io.ReadAll(request.Body)
		require.NoError(t, err)
		test.body = body
		return ctx.NoContent(http.StatusOK)
	})

	e.ServeHTTP(httptest.NewRecorder(), request)
}

// avatarRequest returns a multipart update_credentials request with an avatar, a display name, and,
// optionally, Emissary's languages
func avatarRequest(t *testing.T, avatar []byte, languages ...string) *http.Request {

	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	require.NoError(t, writer.WriteField("display_name", "Ana"))

	for _, language := range languages {
		require.NoError(t, writer.WriteField("emissary[languages][]", language))
	}

	part, err := writer.CreateFormFile("avatar", "me.png")
	require.NoError(t, err)
	_, err = part.Write(avatar)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	request := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", &buffer)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	request.Header.Set("Authorization", "Bearer token")
	return request
}

// randomBytes returns size random bytes, so a truncated or altered upload cannot match by accident
func randomBytes(t *testing.T, size int) []byte {
	result := make([]byte, size)
	_, err := rand.Read(result)
	require.NoError(t, err)
	return result
}

// TestUpdateCredentialsPreferences_Form saves the extension from a form, and hands the route the body exactly
// as it was sent
func TestUpdateCredentialsPreferences_Form(t *testing.T) {

	body := "display_name=Ana&emissary%5Blanguages%5D%5B%5D=pt-BR&emissary%5Bregions%5D%5B%5D=sa"
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer token")

	test := preferencesMiddlewareTest{}
	test.serve(t, request)

	require.True(t, test.reached)
	require.Equal(t, body, string(test.body))
	require.Len(t, test.saved, 1)
	require.Equal(t, []string{"pt-BR"}, *test.saved[0].Languages)
	require.Equal(t, []string{"sa"}, *test.saved[0].Regions)
}

// TestUpdateCredentialsPreferences_AvatarUpload keeps a multipart upload whole: the route reads the same
// avatar, byte for byte, with or without the extension, authorized or not
func TestUpdateCredentialsPreferences_AvatarUpload(t *testing.T) {

	avatar := randomBytes(t, 3<<20)

	// With the extension and an authorized token: saved, and the avatar arrives whole
	test := preferencesMiddlewareTest{}
	test.serve(t, avatarRequest(t, avatar, "cy", "en"))

	require.True(t, test.reached)
	require.Len(t, test.saved, 1)
	require.ElementsMatch(t, []string{"cy", "en"}, *test.saved[0].Languages)
	require.Equal(t, "Ana", test.displayName)
	require.True(t, bytes.Equal(avatar, test.file), "the avatar reaches the route byte for byte")

	// Without the extension: nothing saved, and the avatar arrives whole
	test = preferencesMiddlewareTest{}
	test.serve(t, avatarRequest(t, avatar))

	require.True(t, test.reached)
	require.Empty(t, test.saved)
	require.True(t, bytes.Equal(avatar, test.file))

	// A token the route will refuse: the body is never parsed here, and nothing is saved
	test = preferencesMiddlewareTest{authorizeError: derp.Unauthorized("test", "refused")}
	test.serve(t, avatarRequest(t, avatar, "cy"))

	require.True(t, test.reached, "toot-echo refuses the token itself")
	require.False(t, test.parsedBefore, "an upload is never spooled for a token that is refused")
	require.Empty(t, test.saved)
	require.True(t, bytes.Equal(avatar, test.file))
}

// TestUpdateCredentialsPreferences_ReadsNothingWithoutToken reads no body and authorizes nothing for a request
// that carries no Bearer token, or no extension
func TestUpdateCredentialsPreferences_ReadsNothingWithoutToken(t *testing.T) {

	avatar := randomBytes(t, 64<<10)

	request := avatarRequest(t, avatar, "cy")
	request.Header.Del("Authorization")

	test := preferencesMiddlewareTest{}
	test.serve(t, request)

	require.True(t, test.reached)
	require.Zero(t, test.authorized)
	require.False(t, test.parsedBefore)
	require.Empty(t, test.saved)

	// A form with no extension authorizes nothing (toot-echo still does)
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader("display_name=Ana"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer token")

	test = preferencesMiddlewareTest{}
	test.serve(t, request)

	require.True(t, test.reached)
	require.Zero(t, test.authorized)
	require.Equal(t, "display_name=Ana", string(test.body))
}

// TestUpdateCredentialsPreferences_OnlyItsRoute acts on the route Echo chose, never on a path that only looks
// like it, and never on another method
func TestUpdateCredentialsPreferences_OnlyItsRoute(t *testing.T) {

	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update%5Fcredentials?emissary[languages][]=pt", nil), // routes nowhere
		httptest.NewRequest(http.MethodPost, "/api/v1/accounts/update_credentials?emissary[languages][]=pt", nil),    // not the route's method
		httptest.NewRequest(http.MethodPatch, "/api/v1/emissary/preferences?emissary[languages][]=pt", nil),          // another route
	} {
		request.Header.Set("Authorization", "Bearer token")

		test := preferencesMiddlewareTest{}
		test.serve(t, request)

		require.False(t, test.reached, request.URL.String())
		require.Zero(t, test.authorized, request.URL.String())
		require.Empty(t, test.saved, request.URL.String())
	}
}

// TestUpdateCredentialsPreferences_Failures never stands between a client and its update_credentials: an
// invalid extension, a failed write, and a body too large to read all reach the route as sent
func TestUpdateCredentialsPreferences_Failures(t *testing.T) {

	// JSON whose extension is not a list: ignored, and the route answers as Mastodon would
	body := `{"display_name": "Ana", "emissary": {"languages": "pt"}}`
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer token")

	test := preferencesMiddlewareTest{}
	test.serve(t, request)
	require.True(t, test.reached)
	require.Empty(t, test.saved)
	require.Equal(t, body, string(test.body))

	// A failed write: reported, and the route still runs
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader(`{"emissary": {"languages": ["pt"]}}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer token")

	test = preferencesMiddlewareTest{saveError: errors.New("database is down")}
	test.serve(t, request)
	require.True(t, test.reached)
	require.Len(t, test.saved, 1)

	// A body too large to read: the query string's extension still saves, and the body reaches the route whole
	large := `{"note": "` + strings.Repeat("a", preferencesMaxBody) + `"}`
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials?emissary[languages][]=pt", strings.NewReader(large))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Authorization", "Bearer token")

	test = preferencesMiddlewareTest{}
	test.serve(t, request)
	require.True(t, test.reached)
	require.Len(t, test.saved, 1)
	require.Equal(t, []string{"pt"}, *test.saved[0].Languages)
	require.Equal(t, large, string(test.body))
}
