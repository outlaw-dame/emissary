package build

import (
	"slices"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
)

// quoteListMaxRows is the most quotes a Stream's Quotes list draws
const quoteListMaxRows = 60

// QuotePolicy returns the quote policy this Stream chose for itself ("" when it uses its default), so an
// "Interactions" form can show the choice it saved
func (w Stream) QuotePolicy() string {
	return w._stream.QuotePolicy
}

// EffectiveQuotePolicy returns who may quote this Stream now: "everyone", "followers", or "nobody"
// (model.Stream.EffectiveQuotePolicy)
func (w Stream) EffectiveQuotePolicy() string {
	return w._stream.EffectiveQuotePolicy()
}

// InheritedQuotePolicy returns the quote policy this Stream uses when it chooses none: its Artifact's, or its
// author's default when it was created.  An "Interactions" form labels its "Default" option with it.
func (w Stream) InheritedQuotePolicy() string {
	return model.ChosenQuotePolicy(w._stream.QuotePolicyDefault)
}

// AcceptsQuotes returns TRUE if anyone besides the author may quote this Stream, at least with the right
// relationship (FEP-044f)
func (w Stream) AcceptsQuotes() bool {
	return w._stream.AcceptsQuotes()
}

// QuoteCount returns the number of quotes of this Stream its author approved and has not detached
func (w Stream) QuoteCount() int {
	return w._stream.QuoteCount
}

// InteractionSummary returns one short line saying who may reply to and quote this Stream, such as
// "Anyone can reply · Followers can quote", for a template to show the current state at a glance
func (w Stream) InteractionSummary() string {
	return model.InteractionSummary(w._stream.AcceptsReplies(), w._stream.EffectiveQuotePolicy())
}

// Quotes returns the quotes of this Stream its author approved (the live FEP-044f stamps, and dd4b shares
// recorded the same way), newest first.  Each row's QuoteURI is the quote post, which a template loads through
// .ActivityStream, and its QuoteAuthorizationID is what `detach-quote` posts.  Only the Stream's author and
// those who can view it reach this, because the builder already checked the action.
//
// RULE: A quote that was itself followers-only or direct is listed to the Stream's author alone.  The quote
// post was loaded through the author's client into the shared document cache, so any other viewer's
// .ActivityStream would read it back from there and show a post its own author never showed them.
func (w Stream) Quotes() []model.QuoteAuthorization {

	result, err := w._factory.QuoteAuthorization().QueryLiveByStream(w._session, w._stream.StreamID, quoteListMaxRows)

	if err != nil {
		derp.Report(derp.Wrap(err, "build.Stream.Quotes", "Querying quotes", w._stream.StreamID))
		return make([]model.QuoteAuthorization, 0)
	}

	if w.IsAuthor() {
		return result
	}

	return slices.DeleteFunc(result, func(authorization model.QuoteAuthorization) bool {
		return !authorization.QuoteIsPublic
	})
}
