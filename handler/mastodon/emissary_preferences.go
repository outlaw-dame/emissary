package mastodon

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/labstack/echo/v4"
)

// Mastodon exposes a User's languages to clients in only two ways, and neither is what recommendations need:
// `source[language]` on update_credentials (and `posting:default:language` in GET /api/v1/preferences) is the
// default language of the User's own new posts, and `chosen_languages`, the timeline filter, is settable only in
// Mastodon's web settings (Settings::Preferences::BaseController), never through the API
// (Api::V1::Accounts::CredentialsController permits no such field).  So the languages a User reads, and the
// regions they chose, travel in Emissary's own extension: `emissary[languages][]` and `emissary[regions][]` on
// PATCH /api/v1/accounts/update_credentials, and GET and PATCH /api/v1/emissary/preferences.  Nothing here
// writes a value into a Mastodon field.

// preferencesEntity is Emissary's reading preferences for the signed-in User
type preferencesEntity struct {
	Languages       []string `json:"languages"`        // The languages that rank the User's recommendations, best first
	LanguagesSource string   `json:"languages_source"` // Where they came from: chosen, default, locale, request, or none
	ChosenLanguages []string `json:"chosen_languages"` // The languages the User chose themself (empty when they chose none)
	Regions         []string `json:"regions"`          // The continents the User chose (af, as, eu, na, oc, sa)
}

// preferencesUpdate is the body of an update: each list replaces the stored one when it is sent, and is left
// alone when it is not.  An empty list clears a choice, so the User's derived default ranks again.
type preferencesUpdate struct {
	Languages *[]string `json:"languages"`
	Regions   *[]string `json:"regions"`
}

// isEmpty returns TRUE when the update changes nothing
func (update preferencesUpdate) isEmpty() bool {
	return (update.Languages == nil) && (update.Regions == nil)
}

// store writes the update's lists onto the User, normalized, as a field-scoped write
// (service.User.SetReadingPreferences), so it never overwrites a field another request is saving
func (update preferencesUpdate) store(factory *service.Factory, session data.Session, user *model.User) error {
	return factory.User().SetReadingPreferences(session, user, update.Languages, update.Regions)
}

// preferencesMaxBody bounds the request body read for an update
const preferencesMaxBody = 64 << 10

// errPreferencesTooLarge is returned (with whatever the query string held) for a form or JSON body longer than
// preferencesMaxBody, which is not read for the update
var errPreferencesTooLarge = errors.New("request body is too large to read for reading preferences")

// updateCredentialsRoute is the route toot-echo registers for Mastodon's update_credentials
const updateCredentialsRoute = "/api/v1/accounts/update_credentials"

// isMultipart returns TRUE when a request's body is multipart/form-data
func isMultipart(request *http.Request) bool {
	mediaType, _, _ := mime.ParseMediaType(request.Header.Get(echo.HeaderContentType))
	return mediaType == echo.MIMEMultipartForm
}

// GetEmissaryPreferences serves GET /api/v1/emissary/preferences: the signed-in User's reading languages, where
// they came from, and their regions.  It authorizes as follow suggestions do, with `read` or `read:accounts`.
// When nothing stored names a language, this request's Accept-Language is used, and stored once as the User's
// default (service.User.LanguagePreference).
func GetEmissaryPreferences(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetEmissaryPreferences"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasSuggestionsScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			return derp.Wrap(err, location, "Loading User", auth.UserID)
		}

		languages, source := factory.User().LanguagePreference(session, &user, ctx.Request().Header.Get("Accept-Language"))

		return ctx.JSON(http.StatusOK, preferencesEntity{
			Languages:       languages,
			LanguagesSource: source,
			ChosenLanguages: model.NormalizeLanguages(user.Languages, model.UserLanguagesMax),
			Regions:         model.NormalizeRegions(user.Regions),
		})
	}
}

// PatchEmissaryPreferences serves PATCH (and PUT) /api/v1/emissary/preferences: it replaces the
// signed-in User's chosen languages and regions with the lists sent, as JSON (`{"languages": ["en"]}`) or a form
// (`languages[]=en`), and answers as GET does.  It requires `write` or `write:accounts`, as update_credentials
// does.
func PatchEmissaryPreferences(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.PatchEmissaryPreferences"

	return func(ctx echo.Context) error {

		setSuggestionsCORS(ctx)

		auth, err := authorizeSuggestions(serverFactory, ctx.Request(), hasDismissScope)

		if err != nil {
			return answerSuggestionsRefusal(ctx, err, location)
		}

		update, err := readPreferencesUpdate(ctx.Request(), "")

		if errors.Is(err, errPreferencesTooLarge) {
			return ctx.JSON(http.StatusRequestEntityTooLarge, map[string]string{"error": "The request body is too large"})
		}

		if err != nil {
			return ctx.JSON(http.StatusUnprocessableEntity, map[string]string{"error": "Validation failed: languages and regions must be lists"})
		}

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(ctx.Request()), location)

		if err != nil {
			return err
		}

		defer cancel()

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			return derp.Wrap(err, location, "Loading User", auth.UserID)
		}

		if !update.isEmpty() {
			if err := update.store(factory, session, &user); err != nil {
				return derp.Wrap(err, location, "Saving reading preferences", auth.UserID)
			}
		}

		languages, source := factory.User().LanguagePreference(session, &user, ctx.Request().Header.Get("Accept-Language"))

		return ctx.JSON(http.StatusOK, preferencesEntity{
			Languages:       languages,
			LanguagesSource: source,
			ChosenLanguages: model.NormalizeLanguages(user.Languages, model.UserLanguagesMax),
			Regions:         model.NormalizeRegions(user.Regions),
		})
	}
}

// UpdateCredentialsPreferences reads Emissary's extension on Mastodon's PATCH
// /api/v1/accounts/update_credentials: `emissary[languages][]` and `emissary[regions][]` in a form or multipart
// body (or the query string, as toot-echo also reads it), or `{"emissary": {"languages": [...], "regions":
// [...]}}` in JSON.  toot's request type has no room for it, and toot is not ours to change, so this runs as
// server-wide Echo middleware (after CORS and cross-origin protection) ahead of toot-echo's own handler: on any
// other route, or a request that carries no extension, it does nothing.  It authorizes the token exactly as the
// route will (Authorizer, then `write` or `write:accounts`, then a User); a token it refuses is left for
// toot-echo to refuse, and nothing is saved.  It writes only the two lists (a field-scoped update), then hands
// the request, its body restored byte for byte, to toot-echo, whose handler loads the User afterwards, so
// neither write overwrites the other.
func UpdateCredentialsPreferences(serverFactory *server.Factory) echo.MiddlewareFunc {

	const location = "handler.mastodon.UpdateCredentialsPreferences"

	authorize := func(request *http.Request) (model.Authorization, error) {
		return authorizeSuggestions(serverFactory, request, hasDismissScope)
	}

	save := func(request *http.Request, auth model.Authorization, update preferencesUpdate) error {

		factory, session, cancel, err := statusSession(serverFactory, serverFactory.Hostname(request), location)

		if err != nil {
			return err
		}

		defer cancel()

		// Only the ID is needed: the write matches the User (and never a deleted one) in the database
		user := model.NewUser()
		user.UserID = auth.UserID

		return update.store(factory, session, &user)
	}

	return updateCredentialsPreferences(authorize, save)
}

// updateCredentialsPreferences is UpdateCredentialsPreferences with its authorization and its write passed in,
// so the request handling is tested without a database
func updateCredentialsPreferences(authorize func(*http.Request) (model.Authorization, error), save func(*http.Request, model.Authorization, preferencesUpdate) error) echo.MiddlewareFunc {

	const location = "handler.mastodon.UpdateCredentialsPreferences"

	return func(next echo.HandlerFunc) echo.HandlerFunc {

		return func(ctx echo.Context) error {

			request := ctx.Request()

			// RULE: Match the route Echo chose, never the raw path, so this runs exactly when toot-echo's
			// handler will (an escaped spelling of the path, which routes nowhere, is left alone)
			if (request.Method != http.MethodPatch) || (ctx.Path() != updateCredentialsRoute) {
				return next(ctx)
			}

			// A cheap check first: with no Bearer token there is nothing to save, and nothing is read
			if !strings.HasPrefix(strings.ToLower(request.Header.Get("Authorization")), "bearer ") {
				return next(ctx)
			}

			// RULE: A multipart body (an avatar or header upload) is parsed only for an authorized token, as
			// toot-echo parses it only after authorizing, so an anonymous upload is never read or spooled here
			var auth model.Authorization
			authorized := false

			if isMultipart(request) {

				result, err := authorize(request)

				if err != nil {
					return next(ctx)
				}

				auth, authorized = result, true
			}

			// A form or JSON body too large to read for the extension still has its query string read
			update, err := readPreferencesUpdate(request, "emissary")

			if (err != nil) && !errors.Is(err, errPreferencesTooLarge) {
				return next(ctx)
			}

			if update.isEmpty() {
				return next(ctx)
			}

			if !authorized {

				result, err := authorize(request)

				if err != nil {
					return next(ctx)
				}

				auth = result
			}

			// RULE: The write is finished (and its session closed) before toot-echo's handler loads the User, so
			// its whole-document save carries these lists.  A failed write is reported, and the Mastodon fields
			// still save as they would without it.
			if err := save(request, auth, update); err != nil {
				derp.Report(derp.Wrap(err, location, "Saving reading preferences", auth.UserID))
			}

			return next(ctx)
		}
	}
}

// readPreferencesUpdate reads the languages and regions lists from a request, under a prefix (`emissary` reads
// `emissary[languages][]` and `{"emissary": {...}}`; "" reads `languages[]` and `{...}`), from the query string
// and then the body (a body value wins), and leaves the body readable again, byte for byte.  A body larger than
// preferencesMaxBody is not read for the update (its query string still is).
func readPreferencesUpdate(request *http.Request, prefix string) (preferencesUpdate, error) {

	result := preferencesUpdate{}
	result.readValues(request.URL.Query(), prefix)

	if request.Body == nil {
		return result, nil
	}

	mediaType, _, _ := mime.ParseMediaType(request.Header.Get(echo.HeaderContentType))

	switch mediaType {

	case echo.MIMEMultipartForm:

		// The parsed form is kept on the request, so toot-echo's own ParseMultipartForm reads the same values
		if err := request.ParseMultipartForm(32 << 20); err != nil {
			return result, nil
		}

		if request.MultipartForm != nil {
			result.readValues(request.MultipartForm.Value, prefix)
		}

		return result, nil

	case echo.MIMEApplicationForm, echo.MIMEApplicationJSON:

		body, complete, err := peekBody(request, preferencesMaxBody)

		if err != nil {
			return result, nil
		}

		if !complete {
			return result, errPreferencesTooLarge
		}

		if mediaType == echo.MIMEApplicationForm {

			values, err := url.ParseQuery(string(body))

			if err == nil {
				result.readValues(values, prefix)
			}

			return result, nil
		}

		return result, result.readJSON(body, prefix)
	}

	return result, nil
}

// readValues reads the lists from form values, as `{prefix}[languages][]`, `{prefix}[languages][0]`, ..., or,
// with no prefix, `languages[]`, `languages[0]`, ..., and `languages` itself
func (update *preferencesUpdate) readValues(values url.Values, prefix string) {

	read := func(name string) *[]string {

		base := name

		if prefix != "" {
			base = prefix + "[" + name + "]"
		}

		found := false
		result := make([]string, 0)

		for key, list := range values {

			matches := (key == base+"[]") || (strings.HasPrefix(key, base+"[") && strings.HasSuffix(key, "]"))

			if prefix == "" {
				matches = matches || (key == base)
			}

			if !matches {
				continue
			}

			found = true

			for _, value := range list {
				result = append(result, strings.Split(value, ",")...)
			}
		}

		if !found {
			return nil
		}

		return &result
	}

	if languages := read("languages"); languages != nil {
		update.Languages = languages
	}

	if regions := read("regions"); regions != nil {
		update.Regions = regions
	}
}

// readJSON reads the lists from a JSON body, under the prefix's key when there is one.  A body that is not
// JSON, or a list that is not a list of strings, is an error.
func (update *preferencesUpdate) readJSON(body []byte, prefix string) error {

	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}

	if prefix == "" {
		parsed := preferencesUpdate{}

		if err := json.Unmarshal(body, &parsed); err != nil {
			return err
		}

		update.merge(parsed)
		return nil
	}

	wrapper := map[string]json.RawMessage{}

	if err := json.Unmarshal(body, &wrapper); err != nil {
		return err
	}

	extension, exists := wrapper[prefix]

	if !exists {
		return nil
	}

	parsed := preferencesUpdate{}

	if err := json.Unmarshal(extension, &parsed); err != nil {
		return err
	}

	update.merge(parsed)
	return nil
}

// merge takes every list the other update sends
func (update *preferencesUpdate) merge(other preferencesUpdate) {

	if other.Languages != nil {
		update.Languages = other.Languages
	}

	if other.Regions != nil {
		update.Regions = other.Regions
	}
}

// peekBody reads at most maxBytes of a request's body and puts back a body that reads exactly what the client
// sent, the part read and the rest alike.  complete is FALSE when the body is longer than maxBytes.
func peekBody(request *http.Request, maxBytes int64) ([]byte, bool, error) {

	read, err := io.ReadAll(io.LimitReader(request.Body, maxBytes+1))

	request.Body = readCloser{Reader: io.MultiReader(bytes.NewReader(read), request.Body), Closer: request.Body}

	if err != nil {
		return nil, false, err
	}

	if int64(len(read)) > maxBytes {
		return nil, false, nil
	}

	return read, true, nil
}

// readCloser joins a reader with the original body's Closer
type readCloser struct {
	io.Reader
	io.Closer
}
