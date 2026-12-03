package mastodon

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/labstack/echo/v4"
)

// requestedLanguages reads Emissary's own `languages` parameter: a comma-separated list (`languages=en,pt`), or
// Mastodon's array spelling (`languages[]=en&languages[]=pt`), normalized, at most model.UserLanguagesMax.  It
// returns nothing when the parameter is absent or names no language.
func requestedLanguages(query url.Values) []string {

	values := make([]string, 0)

	for _, key := range []string{"languages", "languages[]"} {
		for _, value := range query[key] {
			values = append(values, strings.Split(value, ",")...)
		}
	}

	return model.NormalizeLanguages(values, model.UserLanguagesMax)
}

// hasInvalidLanguages returns TRUE when a request sends Emissary's `languages` parameter with a value, but names
// no language in it.  Such a request asks for a strict filter it cannot have, so it is refused (422), rather
// than answered unfiltered as if the parameter had not been sent.  An empty value counts as not sent.
func hasInvalidLanguages(query url.Values) bool {

	for _, key := range []string{"languages", "languages[]"} {
		for _, value := range query[key] {
			if strings.TrimSpace(strings.ReplaceAll(value, ",", "")) != "" {
				return len(requestedLanguages(query)) == 0
			}
		}
	}

	return false
}

// answerInvalidLanguages refuses a `languages` parameter that names no language, as Mastodon answers a
// parameter it cannot read
func answerInvalidLanguages(ctx echo.Context) error {
	return ctx.JSON(http.StatusUnprocessableEntity, map[string]string{"error": "Validation failed: languages names no language"})
}

// languageFilterFor returns the languages that rank a recommendation request, and whether the client named them
// itself.  A client that sends `languages` asks for exactly those, strictly: only candidates known to be in one
// of them are returned.  Otherwise the User's own languages rank without hiding anyone (service.User's
// LanguagePreference: chosen, then the stored default, then Locale, then this request's Accept-Language, which
// is then stored once as the default).
func languageFilterFor(factory *service.Factory, session data.Session, user *model.User, request *http.Request) (model.LanguageFilter, bool) {

	if languages := requestedLanguages(request.URL.Query()); len(languages) > 0 {
		return model.LanguageFilter{Languages: languages, Strict: true}, true
	}

	languages, _ := factory.User().LanguagePreference(session, user, request.Header.Get("Accept-Language"))
	return model.NewLanguageFilter(languages), false
}
