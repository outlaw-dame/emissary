package step

import (
	"github.com/benpate/rosetta/mapof"
)

// DetachQuote is a Step that revokes one FEP-044f QuoteAuthorization the signed-in User granted, taking their
// post out of that quote (Bluesky's "Detach quote", Mastodon's "Remove my post from this quote"), on POST.  The
// authorization is named by the posted "quoteAuthorizationId".
type DetachQuote struct{}

// NewDetachQuote returns a fully initialized DetachQuote object
func NewDetachQuote(_ mapof.Any) (DetachQuote, error) {
	return DetachQuote{}, nil
}

// Name returns the name of the step, which is used in debugging.
func (step DetachQuote) Name() string {
	return "detach-quote"
}

// RequiredModel returns the name of the model object that MUST be present in the Template.
// If this value is not empty, then the Template MUST use this model object.
func (step DetachQuote) RequiredModel() string {
	return ""
}

// RequiredStates returns a slice of states that must be defined any Template that uses this Step
func (step DetachQuote) RequiredStates() []string {
	return []string{}
}

// RequiredRoles returns a slice of roles that must be defined any Template that uses this Step
func (step DetachQuote) RequiredRoles() []string {
	return []string{}
}
