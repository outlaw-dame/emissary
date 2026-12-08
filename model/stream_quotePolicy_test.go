package model

import (
	"encoding/json"
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/schema"
	"github.com/stretchr/testify/require"
)

// newQuotePolicyTestStream returns a public Stream by a local author
func newQuotePolicyTestStream() Stream {
	stream := NewStream()
	stream.URL = "https://local.example/" + stream.StreamID.Hex()
	stream.DefaultAllow = Permissions{MagicGroupIDAnonymous}
	stream.AttributedTo = PersonLink{ProfileURL: "https://local.example/@author"}
	return stream
}

// TestStream_InteractionPolicyJSONLD_CanQuote pins the published policy, byte for byte, for each choice: Public
// for anyone, the author's followers collection for followers (as Mastodon writes it), and the author alone for
// "just me" or a private Stream, never an empty list, which FEP-044f and Mastodon read as nobody anyway.  The
// post's own choice wins over its inherited default, and an unknown value is passed over.
func TestStream_InteractionPolicyJSONLD_CanQuote(t *testing.T) {

	encode := func(stream Stream) string {
		result, err := json.Marshal(stream.InteractionPolicyJSONLD())
		require.NoError(t, err)
		return string(result)
	}

	const public = `{"canQuote":{"automaticApproval":["https://www.w3.org/ns/activitystreams#Public"]},"canReply":{"automaticApproval":["https://www.w3.org/ns/activitystreams#Public"]}}`
	const followers = `{"canQuote":{"automaticApproval":["https://local.example/@author/pub/followers"]},"canReply":{"automaticApproval":["https://www.w3.org/ns/activitystreams#Public"]}}`
	const justMe = `{"canQuote":{"automaticApproval":["https://local.example/@author"]},"canReply":{"automaticApproval":["https://www.w3.org/ns/activitystreams#Public"]}}`
	const private = `{"canQuote":{"automaticApproval":["https://local.example/@author"]},"canReply":{"automaticApproval":["https://local.example/@author"]}}`

	stream := newQuotePolicyTestStream()
	require.Equal(t, public, encode(stream), "a Stream saved before the policy existed may be quoted by anyone")

	stream.QuotePolicyDefault = QuotePolicyFollowers
	require.Equal(t, followers, encode(stream), "the inherited default applies")

	stream.QuotePolicy = QuotePolicyEveryone
	require.Equal(t, public, encode(stream), "the post's own choice wins over its default")

	stream.QuotePolicy = QuotePolicyNobody
	require.Equal(t, justMe, encode(stream))

	stream.QuotePolicy = "friends-of-friends"
	require.Equal(t, followers, encode(stream), "an unknown choice is passed over")

	stream.QuotePolicy = QuotePolicyEveryone
	stream.DefaultAllow = Permissions{MagicGroupIDAuthenticated}
	require.Equal(t, private, encode(stream), "a private Stream may be quoted by nobody, whatever was chosen")
	require.Equal(t, QuotePolicyNobody, stream.EffectiveQuotePolicy())
	require.False(t, stream.AcceptsQuotes())

	// The published policy reads back through hannibal as Mastodon reads it
	stream = newQuotePolicyTestStream()
	document := streams.NewDocument(map[string]any{vocab.PropertyInteractionPolicy: map[string]any(stream.InteractionPolicyJSONLD())})
	request := streams.InteractionRequest{ActorID: "https://remote.example/users/alice", AuthorID: stream.AttributedTo.ProfileURL}
	require.Equal(t, streams.InteractionAllowed, document.InteractionPolicy().CanInteract(vocab.PropertyCanQuote, request))

	stream.QuotePolicy = QuotePolicyNobody
	document = streams.NewDocument(map[string]any{vocab.PropertyInteractionPolicy: map[string]any(stream.InteractionPolicyJSONLD())})
	require.Equal(t, streams.InteractionDenied, document.InteractionPolicy().CanInteract(vocab.PropertyCanQuote, request))
}

// TestStream_PaywalledQuoteShowsFreePart lets a paywalled Article be quoted, and pins that what a quote shows,
// the published body, holds the free part and a link, never the part for subscribers
func TestStream_PaywalledQuoteShowsFreePart(t *testing.T) {

	stream := newQuotePolicyTestStream()
	stream.Content = Content{HTML: "<p>The free part</p>"}
	stream.ContentRestricted = Content{HTML: "<p>For subscribers only</p>"}

	require.True(t, stream.AcceptsQuotes(), "a paywalled public Article is quotable")
	require.Contains(t, stream.PublishedContentHTML(), "The free part")
	require.Contains(t, stream.PublishedContentHTML(), "Continue reading")
	require.NotContains(t, stream.PublishedContentHTML(), "For subscribers only")
}

// TestStream_QuotePolicySchema writes the post's own choice and its default through the schema, and refuses a
// value Mastodon does not define
func TestStream_QuotePolicySchema(t *testing.T) {

	stream := newQuotePolicyTestStream()
	s := schema.New(StreamSchema())

	require.Nil(t, s.Set(&stream, "quotePolicy", QuotePolicyFollowers))
	require.Equal(t, QuotePolicyFollowers, stream.QuotePolicy)

	require.Nil(t, s.Set(&stream, "quotePolicy", ""))
	require.Equal(t, "", stream.QuotePolicy, "empty means: use the default")

	require.Nil(t, s.Set(&stream, "quotePolicyDefault", QuotePolicyNobody))
	require.Equal(t, QuotePolicyNobody, stream.EffectiveQuotePolicy())

	stream.QuotePolicy = "friends"
	_, err := s.Validate(&stream)
	require.Error(t, err, "an unknown policy is refused")
}

// TestStream_QuoteApprovalToot pins Mastodon's QuoteApproval entity and the quotes count
func TestStream_QuoteApprovalToot(t *testing.T) {

	stream := newQuotePolicyTestStream()
	stream.QuoteCount = 3

	status := stream.Toot("https://local.example")
	require.Equal(t, 3, status.QuotesCount)
	require.Equal(t, []string{"public"}, status.QuoteApproval.Automatic)
	require.Equal(t, []string{}, status.QuoteApproval.Manual)
	require.Equal(t, "denied", status.QuoteApproval.CurrentUser, "Emissary cannot author a quote through the API yet")

	stream.QuotePolicy = QuotePolicyFollowers
	require.Equal(t, []string{"followers"}, stream.QuoteApprovalToot().Automatic)

	stream.QuotePolicy = QuotePolicyNobody
	encoded, err := json.Marshal(stream.QuoteApprovalToot())
	require.NoError(t, err)
	require.JSONEq(t, `{"automatic":[],"manual":[],"current_user":"denied"}`, string(encoded))

	require.Equal(t, "public", MastodonQuotePolicy(""))
	require.Equal(t, "followers", MastodonQuotePolicy(QuotePolicyFollowers))
	require.Equal(t, "nobody", MastodonQuotePolicy(QuotePolicyNobody))

	policy, ok := QuotePolicyFromMastodon("followers")
	require.True(t, ok)
	require.Equal(t, QuotePolicyFollowers, policy)

	_, ok = QuotePolicyFromMastodon("friends")
	require.False(t, ok)
}

// TestInteractionSummary is the line a template shows for a post's interactions
func TestInteractionSummary(t *testing.T) {
	require.Equal(t, "Anyone can reply · Anyone can quote", InteractionSummary(true, ""))
	require.Equal(t, "Anyone can reply · Followers can quote", InteractionSummary(true, QuotePolicyFollowers))
	require.Equal(t, "No replies · No quotes", InteractionSummary(false, QuotePolicyNobody))
	require.Equal(t, "Just me", QuotePolicyLabel(QuotePolicyNobody))
}
