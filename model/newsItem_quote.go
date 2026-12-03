package model

// Quote states stored in NewsItem.QuoteState: whether the author of the post a NewsItem quotes consented to
// the quote.  The first five are Mastodon's Quote states (https://docs.joinmastodon.org/entities/Quote/), so
// the Mastodon API passes them through; "legacy" is a quote named only by a property older than FEP-044f
// (`quoteUrl`, `quoteUri`, `_misskey_quote`), which Mastodon does not show as a quote either.
const (
	// QuoteStatePending: not verified yet, or no consent was offered (no stamp, or an FEP-dd4b quote the
	// quoted author has not listed in their shares).  Shown without the quoted post, per FEP-044f.
	QuoteStatePending = "pending"

	// QuoteStateAccepted: a valid FEP-044f stamp, a self-quote, or an FEP-dd4b quote the quoted author lists in
	// their shares collection
	QuoteStateAccepted = "accepted"

	// QuoteStateRejected: the stamp named does not authorize this quote
	QuoteStateRejected = "rejected"

	// QuoteStateRevoked: the quoted author revoked the stamp (it is gone, or a Delete of it arrived)
	QuoteStateRevoked = "revoked"

	// QuoteStateDeleted: the quoted post is gone
	QuoteStateDeleted = "deleted"

	// QuoteStateLegacy: named only by a pre-FEP-044f property, so there is nothing to verify
	QuoteStateLegacy = "legacy"
)

// HasQuote returns TRUE if this NewsItem quotes another post
func (newsItem NewsItem) HasQuote() bool {
	return newsItem.Quote != ""
}

// IsQuoteAccepted returns TRUE if the quoted author consented to this quote, so a reader may see the quoted
// post embedded
func (newsItem NewsItem) IsQuoteAccepted() bool {
	return newsItem.QuoteState == QuoteStateAccepted
}
