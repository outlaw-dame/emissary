package build

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
)

// GuestSigninConfirm is the Builder for the page behind a guest signin link, which asks the guest to press a
// button before they are signed in.  The visitor is NOT signed in yet, so it carries only what the page shows.
type GuestSigninConfirm struct {
	_identifier string
	_action     string

	Theme
}

// NewGuestSigninConfirm returns a fully initialized GuestSigninConfirm builder.  The identifier is already masked,
// and the action is the path that the confirmation is posted to.
func NewGuestSigninConfirm(factory Factory, session data.Session, request *http.Request, response http.ResponseWriter, maskedIdentifier string, action string) GuestSigninConfirm {
	return GuestSigninConfirm{
		_identifier: maskedIdentifier,
		_action:     action,
		Theme:       NewTheme(factory, session, request, response),
	}
}

// Identifier returns the masked address that the guest is about to sign in as
func (w GuestSigninConfirm) Identifier() string {
	return w._identifier
}

// Action returns the path that the confirmation form posts to
func (w GuestSigninConfirm) Action() string {
	return w._action
}

// MaskIdentifier hides most of an identifier, so a page that anyone holding a link can open does not
// spell out the address it was sent to.  "jane@example.com" becomes "j***@example.com".
func MaskIdentifier(identifierType string, identifier string) string {

	switch identifierType {

	case model.IdentifierTypeEmail:

		local, domain, found := strings.Cut(identifier, "@")

		if !found || (local == "") {
			return "***"
		}

		return string([]rune(local)[:1]) + "***@" + domain

	// A fediverse actor is a public address, but its path is not needed to tell which site it is on
	default:

		parsed, err := url.Parse(identifier)

		if (err != nil) || (parsed.Host == "") {
			return "***"
		}

		return parsed.Scheme + "://" + parsed.Host + "/..."
	}
}
