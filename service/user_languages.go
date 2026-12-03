package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/derp"
)

// LanguagePreference returns the languages a User reads, by model.User.LanguagePreference, from what is stored
// and then from this request's Accept-Language header.  When nothing stored names a language and the header
// does, it also stores the header's languages as the User's LanguagesDefault, once: the write matches only a
// User with no chosen and no default languages (queries.UserSetLanguagesDefault), so of several servers
// deriving them at once one writes, and every later request on any server reads the same stored default.  A
// failed write is reported and costs nothing but the write; this request still uses the derived languages.
func (service *User) LanguagePreference(session data.Session, user *model.User, acceptLanguage string) ([]string, string) {

	const location = "service.User.LanguagePreference"

	languages, source := user.LanguagePreference(acceptLanguage)

	if (source != model.LanguageSourceRequest) || user.IsNew() {
		return languages, source
	}

	wrote, err := queries.UserSetLanguagesDefault(session.Context(), service.collection(session), user.UserID, languages)

	if err != nil {
		derp.Report(derp.Wrap(err, location, "Storing derived languages", user.UserID))
		return languages, source
	}

	if wrote {
		user.LanguagesDefault = languages
		return languages, model.LanguageSourceDefault
	}

	return languages, source
}

// DeriveLanguagesDefault sets a new User's LanguagesDefault from a request's Accept-Language header before the
// User is first saved, when the User chose no languages.  A sign-up form calls it, so the device's languages
// are stored with the account from the start.
func DeriveLanguagesDefault(user *model.User, acceptLanguage string) {

	if (len(user.Languages) > 0) || (len(user.LanguagesDefault) > 0) {
		return
	}

	user.LanguagesDefault = model.ParseAcceptLanguage(acceptLanguage, model.UserLanguagesDefaultMax)
}

// SetReadingPreferences stores the languages and regions a User chose, normalized, each only when it is not nil,
// with a field-scoped write (queries.UserSetReadingPreferences) rather than a whole-document Save: neither is
// federated or derived from anything else, and a Save would overwrite every other field with this request's
// copy.  An empty list clears the choice.  It also updates the User in memory, so the caller answers with what
// was stored.
func (service *User) SetReadingPreferences(session data.Session, user *model.User, languages *[]string, regions *[]string) error {

	const location = "service.User.SetReadingPreferences"

	var languagesValue, regionsValue []string

	if languages != nil {
		languagesValue = model.NormalizeLanguages(*languages, model.UserLanguagesMax)
	}

	if regions != nil {
		regionsValue = model.NormalizeRegions(*regions)
	}

	if err := queries.UserSetReadingPreferences(session.Context(), service.collection(session), user.UserID, languagesValue, regionsValue); err != nil {
		return derp.Wrap(err, location, "Storing reading preferences", user.UserID)
	}

	if languages != nil {
		user.Languages = languagesValue
	}

	if regions != nil {
		user.Regions = regionsValue
	}

	return nil
}
