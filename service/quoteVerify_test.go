package service

import (
	"fmt"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// fakeQuoteLoader serves documents by URL, and a 404 for anything else
func fakeQuoteLoader(documents ...mapof.Any) func(string, ...any) (streams.Document, error) {

	byURL := make(map[string]mapof.Any, len(documents))

	for _, document := range documents {
		byURL[document.GetString("id")] = document
	}

	return func(url string, _ ...any) (streams.Document, error) {
		if document, ok := byURL[url]; ok {
			return streams.NewDocument(document), nil
		}
		return streams.NilDocument(), derp.NotFound("fakeQuoteLoader", "Not found", url)
	}
}

// TestVerifyQuoteState follows FEP-044f's "Verifying third-party quote posts", and FEP-dd4b's shares consent
func TestVerifyQuoteState(t *testing.T) {

	const alice = "https://quoted.example/users/alice"
	const bob = "https://quoting.example/users/bob"
	const quoted = "https://quoted.example/statuses/1"
	const quotePost = "https://quoting.example/statuses/2"
	const stampURL = "https://quoted.example/users/alice/stamps/1"

	quotedPost := mapof.Any{"id": quoted, "type": "Note", "attributedTo": alice, "shares": "https://quoted.example/statuses/1/shares"}

	post := func(values mapof.Any) streams.Document {
		base := mapof.Any{"id": quotePost, "type": "Note", "attributedTo": bob, "quote": quoted}
		for key, value := range values {
			base[key] = value
		}
		return streams.NewDocument(base)
	}

	stamp := func(values mapof.Any) mapof.Any {
		base := mapof.Any{"id": stampURL, "type": "QuoteAuthorization", "attributedTo": alice, "interactingObject": quotePost, "interactionTarget": quoted}
		for key, value := range values {
			base[key] = value
		}
		return base
	}

	check := func(expected string, load func(string, ...any) (streams.Document, error), document streams.Document) {
		t.Helper()
		state, err := VerifyQuoteState(load, document)
		require.NoError(t, err)
		require.Equal(t, expected, state)
	}

	withStamp := post(mapof.Any{"quoteAuthorization": stampURL})

	check(model.QuoteStateAccepted, fakeQuoteLoader(quotedPost, stamp(nil)), withStamp)
	check(model.QuoteStatePending, fakeQuoteLoader(quotedPost), post(nil))
	check(model.QuoteStateRevoked, fakeQuoteLoader(quotedPost), withStamp)
	check(model.QuoteStateDeleted, fakeQuoteLoader(), withStamp)
	check(model.QuoteStateRejected, fakeQuoteLoader(quotedPost, stamp(mapof.Any{"interactingObject": "https://quoting.example/statuses/3"})), withStamp)
	check(model.QuoteStateRejected, fakeQuoteLoader(quotedPost, stamp(mapof.Any{"interactionTarget": "https://quoted.example/statuses/9"})), withStamp)
	check(model.QuoteStateRejected, fakeQuoteLoader(quotedPost, stamp(mapof.Any{"attributedTo": "https://quoted.example/users/mallory"})), withStamp)
	check(model.QuoteStateRejected, fakeQuoteLoader(quotedPost, stamp(mapof.Any{"type": "Note"})), withStamp)

	// A stamp on another origin than the quoted author's is not authentic (BUG-223), and is never even loaded
	elsewhere := post(mapof.Any{"quoteAuthorization": "https://quoting.example/stamps/1"})
	check(model.QuoteStateRejected, fakeQuoteLoader(quotedPost, stamp(mapof.Any{"id": "https://quoting.example/stamps/1"})), elsewhere)

	// A self-quote needs no stamp
	check(model.QuoteStateAccepted, fakeQuoteLoader(quotedPost), post(mapof.Any{"id": "https://quoted.example/statuses/5", "attributedTo": alice}))

	// A post on another origin that merely claims the quoted author is no self-quote: it needs a stamp like any quote
	check(model.QuoteStatePending, fakeQuoteLoader(quotedPost), post(mapof.Any{"attributedTo": alice}))
	spoofedAnnounce := streams.NewDocument(mapof.Any{"id": "https://quoting.example/announces/9", "type": "Announce", "actor": alice, "object": quoted, "content": "<p>Me again</p>"})
	check(model.QuoteStatePending, fakeQuoteLoader(quotedPost), spoofedAnnounce)

	// FEP-dd4b: accepted only when the quoted author's shares list the Announce
	const announce = "https://quoting.example/announces/1"
	dd4b := streams.NewDocument(mapof.Any{"id": announce, "type": "Announce", "actor": bob, "object": quoted, "content": "<p>Worth reading</p>"})

	shares := mapof.Any{"id": "https://quoted.example/statuses/1/shares", "type": "OrderedCollection", "orderedItems": []any{announce}}
	check(model.QuoteStateAccepted, fakeQuoteLoader(quotedPost, shares), dd4b)

	emptyShares := mapof.Any{"id": "https://quoted.example/statuses/1/shares", "type": "OrderedCollection", "totalItems": 3}
	check(model.QuoteStatePending, fakeQuoteLoader(quotedPost, emptyShares), dd4b)
}

// TestIsQuoteAnnounce tells an FEP-dd4b quote from a boost
func TestIsQuoteAnnounce(t *testing.T) {

	announce := func(values mapof.Any) streams.Document {
		base := mapof.Any{"id": "https://remote.example/announces/1", "type": "Announce", "actor": "https://remote.example/users/bob", "object": "https://local.example/1"}
		for key, value := range values {
			base[key] = value
		}
		return streams.NewDocument(base)
	}

	require.False(t, IsQuoteAnnounce(announce(nil)), "a bare boost")
	require.False(t, IsQuoteAnnounce(announce(mapof.Any{"content": "  <p> </p> "})), "markup with no words is no commentary")
	require.True(t, IsQuoteAnnounce(announce(mapof.Any{"content": "<p>I think this is a good point</p>"})))
	require.True(t, IsQuoteAnnounce(announce(mapof.Any{"inReplyTo": "https://remote.example/notes/9"})))
	require.False(t, IsQuoteAnnounce(streams.NewDocument(mapof.Any{"type": "Note", "content": "hello"})))
}

// TestNewsItemQuote reads the quote a newsfeed item records, and the state it starts in
func TestNewsItemQuote(t *testing.T) {

	quote, state, stamp := newsItemQuote(streams.NewDocument(mapof.Any{"id": "https://a.example/2", "quote": "https://b.example/1", "quoteAuthorization": "https://b.example/stamps/1"}))
	require.Equal(t, []string{"https://b.example/1", model.QuoteStatePending, "https://b.example/stamps/1"}, []string{quote, state, stamp})

	quote, state, _ = newsItemQuote(streams.NewDocument(mapof.Any{"id": "https://a.example/2", "_misskey_quote": "https://b.example/1"}))
	require.Equal(t, []string{"https://b.example/1", model.QuoteStateLegacy}, []string{quote, state}, "a quote older than FEP-044f cannot be verified")

	quote, state, _ = newsItemQuote(streams.NewDocument(mapof.Any{"id": "https://a.example/announces/1", "type": "Announce", "object": "https://b.example/1", "content": "Look"}))
	require.Equal(t, []string{"https://b.example/1", model.QuoteStatePending}, []string{quote, state})

	quote, _, _ = newsItemQuote(streams.NewDocument(mapof.Any{"id": "https://a.example/2", "type": "Note"}))
	require.Empty(t, quote)

	require.Equal(t, []string{"https://b.example/1"}, quotedURLs(streams.NewDocument(mapof.Any{"type": "Announce", "object": "https://b.example/1", "content": "Look"})), "a dd4b quote's object is filtered like any quote")
}

// TestAnnounceBindsTo drops a fetched Announce that is not the quote its signed sender made
func TestAnnounceBindsTo(t *testing.T) {

	const alice = "https://remote.example/users/alice"
	const mallory = "https://remote.example/users/mallory"
	const quoted = "https://local.example/@abc/post-1"

	announce := func(overrides mapof.Any) streams.Document {
		document := mapof.Any{"id": alice + "/announces/1", "type": "Announce", "actor": alice, "object": quoted, "content": "<p>Look</p>"}
		for key, value := range overrides {
			document[key] = value
		}
		return streams.NewDocument(document)
	}

	require.True(t, announceBindsTo(announce(nil), alice, quoted))
	require.False(t, announceBindsTo(announce(mapof.Any{"actor": mallory}), alice, quoted), "the fetched document names someone else")
	require.False(t, announceBindsTo(announce(nil), mallory, quoted), "the sender is not the actor the document names")
	require.False(t, announceBindsTo(announce(mapof.Any{"object": "https://local.example/@abc/post-2"}), alice, quoted), "it quotes another post")
	require.False(t, announceBindsTo(announce(mapof.Any{"id": "https://elsewhere.example/announces/1"}), alice, quoted), "it is not on the sender's origin")
	require.False(t, announceBindsTo(announce(nil), "", quoted))
	require.False(t, announceBindsTo(announce(nil), alice, ""))
}

// TestDD4BConsent_Errors separates a shares collection that has no consent on record from one that could not
// be read right now
func TestDD4BConsent_Errors(t *testing.T) {

	const quotedID = "https://quoted.example/statuses/1"
	const sharesID = quotedID + "/shares"
	const announce = "https://quoting.example/announces/1"

	quoted := streams.NewDocument(mapof.Any{"id": quotedID, "shares": sharesID})

	failWith := func(err error) func(string, ...any) (streams.Document, error) {
		return func(string, ...any) (streams.Document, error) { return streams.NilDocument(), err }
	}

	// A 404 or a 403 is the origin's answer, and asking again gets the same one
	for _, err := range []error{derp.NotFound("test", "gone"), derp.Forbidden("test", "refused")} {
		state, loadErr := dd4bConsent(failWith(err), quoted, announce)
		require.NoError(t, loadErr)
		require.Equal(t, model.QuoteStatePending, state)
	}

	// A throttled or failing origin is retried, never read as "no consent"
	for _, err := range []error{derp.Internal("test", "server error"), derp.BadGateway("test", "bad gateway"), derp.Internal("test", "slow down", derp.WithCode(429))} {
		state, loadErr := dd4bConsent(failWith(err), quoted, announce)
		require.Error(t, loadErr)
		require.Empty(t, state)
	}

	// A failure on a later page is retried too
	calls := 0
	page := func(string, ...any) (streams.Document, error) {
		calls++
		if calls == 1 {
			return streams.NewDocument(mapof.Any{"id": sharesID, "type": "OrderedCollection", "first": sharesID + "?page=1"}), nil
		}
		return streams.NilDocument(), derp.Internal("test", "server error")
	}
	_, err := dd4bConsent(page, quoted, announce)
	require.Error(t, err)
}

// TestDD4BConsent_Pages finds an Announce beyond the old three-page window, and leaves a collection longer than
// the limits pending instead of reading it as missing
func TestDD4BConsent_Pages(t *testing.T) {

	const quotedID = "https://quoted.example/statuses/1"
	const sharesID = quotedID + "/shares"
	const announce = "https://quoting.example/announces/1"

	quoted := streams.NewDocument(mapof.Any{"id": quotedID, "shares": sharesID})

	// pages(n, last) serves n pages of one item each, then `last` on the final page
	pages := func(count int, last string) func(string, ...any) (streams.Document, error) {
		return func(url string, _ ...any) (streams.Document, error) {

			index := 0
			if url != sharesID {
				_, _ = fmt.Sscanf(url, sharesID+"?page=%d", &index)
			}

			document := mapof.Any{"id": url, "type": "OrderedCollectionPage", "orderedItems": []any{fmt.Sprintf("https://quoting.example/other/%d", index)}}

			if index == count-1 {
				document["orderedItems"] = []any{last}
			}

			if index < count-1 {
				document["next"] = fmt.Sprintf("%s?page=%d", sharesID, index+1)
			}

			return streams.NewDocument(document), nil
		}
	}

	state, err := dd4bConsent(pages(10, announce), quoted, announce)
	require.NoError(t, err)
	require.Equal(t, model.QuoteStateAccepted, state, "ten pages in, past the old window")

	state, err = dd4bConsent(pages(dd4bSharesMaxPages+5, announce), quoted, announce)
	require.NoError(t, err)
	require.Equal(t, model.QuoteStatePending, state, "past the page limit it stays pending")

	// The collection is read past the shared cache, so a removal is seen
	var sawOptions bool
	spy := func(url string, options ...any) (streams.Document, error) {
		sawOptions = len(options) > 0
		return pages(1, "x")(url, options...)
	}
	_, err = dd4bConsent(spy, quoted, announce)
	require.NoError(t, err)
	require.True(t, sawOptions)
}

// TestIsRetryable retries what may succeed later, and nothing else
func TestIsRetryable(t *testing.T) {
	require.True(t, isRetryable(derp.Internal("test", "boom")))
	require.True(t, isRetryable(derp.Internal("test", "slow down", derp.WithCode(429))))
	require.False(t, isRetryable(derp.NotFound("test", "gone")))
	require.False(t, isRetryable(derp.Forbidden("test", "refused")))
}
