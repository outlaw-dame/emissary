package model

import (
	"net/url"
	"strings"

	"github.com/benpate/derp"
)

// Bounds on a User's aliases (User.AlsoKnownAs), the other accounts that this one says it is.
const (
	UserAlsoKnownAsMax       = 8    // The most aliases a User may list.  A person has a handful of old accounts, not hundreds.
	UserAlsoKnownAsMaxLength = 2048 // The longest an alias may be, in bytes.  Longer than any real actor URL.
)

// PropertyAlsoKnownAs and PropertyMovedTo are the actor properties that carry a Move between two accounts
const (
	PropertyAlsoKnownAs = "alsoKnownAs"
	PropertyMovedTo     = "movedTo"
)

// ContextMoveTerms declares alsoKnownAs and movedTo as Mastodon does (app/helpers/context_helper.rb), because the
// ActivityStreams context does not define them.  An actor's @context carries it only when the actor publishes
// one of the two, so every other actor document stays what it was.
var ContextMoveTerms = map[string]any{
	PropertyAlsoKnownAs: map[string]any{"@id": "as:alsoKnownAs", "@type": "@id"},
	PropertyMovedTo:     map[string]any{"@id": "as:movedTo", "@type": "@id"},
}

// NormalizeAlsoKnownAs checks the aliases a User wants to list and returns them in their stored form: trimmed,
// each once, in the order given.  Any value that is not acceptable refuses the whole list, so nothing is
// silently dropped or truncated.  An alias is an absolute https URL (http only when the User's own profile is
// http, which is a development server) of at most UserAlsoKnownAsMaxLength bytes, with a host, no credentials,
// no fragment, no control characters or spaces, and it is never the User's own address.  An alias names the
// account it is claimed for, and nothing more: it does not move anything until that account's own `movedTo`
// agrees (see service.VerifyMove).
func NormalizeAlsoKnownAs(values []string, profileURL string) ([]string, error) {

	const location = "model.NormalizeAlsoKnownAs"

	// RULE: The count is checked before any value is read, so a huge list costs one comparison
	if len(values) > UserAlsoKnownAsMax {
		return nil, derp.BadRequest(location, "Too many aliases", "max", UserAlsoKnownAsMax)
	}

	allowHTTP := strings.HasPrefix(strings.ToLower(profileURL), "http://")
	result := make([]string, 0, len(values))

	for _, value := range values {

		value = strings.TrimSpace(value)

		if value == "" {
			continue
		}

		if err := validateAlias(value, profileURL, allowHTTP); err != nil {
			return nil, err
		}

		if !containsString(result, value) {
			result = append(result, value)
		}
	}

	if len(result) == 0 {
		return nil, nil
	}

	return result, nil
}

// NormalizeAliasFields stores the User's aliases in their normalized form (see NormalizeAlsoKnownAs), or returns
// the error and leaves them as they were.  `profileURL` is the address the actor will have once saved, which an
// alias can never be.
func (user *User) NormalizeAliasFields(profileURL string) error {

	aliases, err := NormalizeAlsoKnownAs(user.AlsoKnownAs, profileURL)

	if err != nil {
		return err
	}

	user.AlsoKnownAs = aliases
	return nil
}

// validateAlias returns an error unless the value is an acceptable alias (see NormalizeAlsoKnownAs)
func validateAlias(value string, profileURL string, allowHTTP bool) error {

	const location = "model.validateAlias"

	if len(value) > UserAlsoKnownAsMaxLength {
		return derp.BadRequest(location, "Alias is too long", "max", UserAlsoKnownAsMaxLength)
	}

	for _, character := range value {
		if (character <= ' ') || (character == 0x7f) || (character == '\\') || (character > 0x7f) {
			return derp.BadRequest(location, "Alias must be a plain URL")
		}
	}

	parsed, err := url.Parse(value)

	if err != nil {
		return derp.BadRequest(location, "Alias must be a URL")
	}

	scheme := strings.ToLower(parsed.Scheme)

	if (scheme != "https") && ((scheme != "http") || !allowHTTP) {
		return derp.BadRequest(location, "Alias must be an https URL")
	}

	if (parsed.Host == "") || (parsed.Hostname() == "") || (parsed.User != nil) || (parsed.Fragment != "") || parsed.Opaque != "" {
		return derp.BadRequest(location, "Alias must be a URL with a host, and no credentials or fragment")
	}

	if (profileURL != "") && strings.EqualFold(strings.TrimRight(value, "/"), strings.TrimRight(profileURL, "/")) {
		return derp.BadRequest(location, "An account cannot be its own alias")
	}

	return nil
}
