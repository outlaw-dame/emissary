package mastodon

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
)

// TestQuoteEntity_Shape pins Mastodon's Quote entity for each consent state: the quoted post is embedded only
// when its author consented, shallow, and a legacy quote is no quote at all
func TestQuoteEntity_Shape(t *testing.T) {

	const quoted = "https://remote.example/statuses/1"

	loaded := 0
	loader := func(url string) (object.Status, string) {
		loaded++
		nested := &object.Quote{State: "accepted"}
		return object.Status{ID: "q1", URI: url, Content: "<p>Quoted</p>", Quote: nested}, model.QuoteStateAccepted
	}

	encode := func(quote *object.Quote) string {
		result, err := json.Marshal(quote)
		require.NoError(t, err)
		return string(result)
	}

	require.Nil(t, quoteEntity("", model.QuoteStatePending, loader), "a post that quotes nothing")
	require.Nil(t, quoteEntity(quoted, model.QuoteStateLegacy, loader), "a quote older than FEP-044f is not a quote, as on Mastodon")

	require.JSONEq(t, `{"state":"pending"}`, encode(quoteEntity(quoted, model.QuoteStatePending, loader)))
	require.JSONEq(t, `{"state":"revoked"}`, encode(quoteEntity(quoted, model.QuoteStateRevoked, loader)))
	require.JSONEq(t, `{"state":"rejected"}`, encode(quoteEntity(quoted, model.QuoteStateRejected, loader)))
	require.Equal(t, 0, loaded, "an unapproved quote never loads the quoted post")

	accepted := quoteEntity(quoted, model.QuoteStateAccepted, loader)
	require.Equal(t, "accepted", accepted.State)
	require.Equal(t, quoted, accepted.QuotedStatus.URI)
	require.Nil(t, accepted.QuotedStatus.Quote, "the quoted status is shallow")

	gone := quoteEntity(quoted, model.QuoteStateAccepted, func(string) (object.Status, string) { return object.Status{}, model.QuoteStateDeleted })
	require.JSONEq(t, `{"state":"deleted"}`, encode(gone))

	private := quoteEntity(quoted, model.QuoteStateAccepted, func(string) (object.Status, string) { return object.Status{}, quoteStateUnauthorized })
	require.JSONEq(t, `{"state":"unauthorized"}`, encode(private), "a quoted post that is not public is never embedded")
}

// TestRemapRemoteQuote remaps a remote server's quoted status one level deep, as the status itself is remapped
func TestRemapRemoteQuote(t *testing.T) {

	require.Nil(t, remapRemoteQuote(nil))

	inner := remoteStatus("https://example.com/users/bob/statuses/1", "2026-09-18T09:00:00.000Z")
	inner.Quote = &object.Quote{State: "accepted"}

	status := remoteStatus("https://example.com/users/alice/statuses/2", "2026-09-18T10:00:00.000Z")
	status.Quote = &object.Quote{State: "accepted", QuotedStatus: &inner}

	result, ok := remapRemoteStatus(status)
	require.True(t, ok)
	require.Equal(t, "accepted", result.Quote.State)
	require.Equal(t, model.EncodeRemoteStatusID(inner.URI), result.Quote.QuotedStatus.ID, "the quoted status gets this server's id")
	require.Nil(t, result.Quote.QuotedStatus.Quote, "one level deep")
	require.Nil(t, result.QuoteApproval)
}
