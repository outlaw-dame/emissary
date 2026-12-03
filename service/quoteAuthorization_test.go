package service

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const quoteTestHost = "https://local.example"

// quoteRequestActivity returns a QuoteRequest as Mastodon sends it, with the quote post embedded
func quoteRequestActivity(actor string, object string, instrument any) streams.Document {
	return streams.NewDocument(mapof.Any{
		"@context":   []any{vocab.ContextTypeActivityStreams, vocab.ContextTypeQuotePosts},
		"id":         actor + "/quote_requests/1",
		"type":       vocab.ActivityTypeQuoteRequest,
		"actor":      actor,
		"object":     object,
		"instrument": instrument,
	})
}

// TestParseQuoteRequest binds a QuoteRequest to its signer's origin and to this server, reading ids only
func TestParseQuoteRequest(t *testing.T) {

	const alice = "https://remote.example/users/alice"
	object := quoteTestHost + "/" + primitive.NewObjectID().Hex()

	embedded := mapof.Any{"id": alice + "/statuses/1", "type": "Note", "quote": object, "content": "untrusted"}

	request, err := ParseQuoteRequest(quoteTestHost, quoteRequestActivity(alice, object, embedded))
	require.NoError(t, err)
	require.Equal(t, alice+"/statuses/1", request.InstrumentID, "an embedded instrument is read for its id alone")
	require.Equal(t, object, request.ObjectID)
	require.Equal(t, alice, request.QuoterActorID)

	// The quoted post must be on this server
	_, err = ParseQuoteRequest(quoteTestHost, quoteRequestActivity(alice, "https://elsewhere.example/1", alice+"/statuses/1"))
	require.True(t, derp.IsClientError(err))

	// The quote post must be on the signer's own origin (BUG-223)
	_, err = ParseQuoteRequest(quoteTestHost, quoteRequestActivity(alice, object, "https://mallory.example/statuses/1"))
	require.True(t, derp.IsForbidden(err))

	// An http quote post does not share an https actor's origin
	_, err = ParseQuoteRequest(quoteTestHost, quoteRequestActivity(alice, object, "http://remote.example/statuses/1"))
	require.True(t, derp.IsForbidden(err))

	require.True(t, IsQuoteRequest(quoteRequestActivity(alice, object, embedded)))
	require.True(t, IsQuoteRequest(streams.NewDocument(mapof.Any{"type": "https://w3id.org/fep/044f#QuoteRequest"})))
	require.False(t, IsQuoteRequest(streams.NewDocument(mapof.Any{"type": "Announce"})))
}

// TestQuoteDecision_Approves is the whole consent rule, Mastodon's quote_policy_for_account without manual review
func TestQuoteDecision_Approves(t *testing.T) {

	cases := []struct {
		name     string
		decision quoteDecision
		expected bool
	}{
		{"anyone", quoteDecision{Published: true, Policy: model.QuotePolicyEveryone}, true},
		{"anyone, but blocked or muted", quoteDecision{Published: true, Policy: model.QuotePolicyEveryone, Blocked: true}, false},
		{"followers, a follower", quoteDecision{Published: true, Policy: model.QuotePolicyFollowers, Follower: true}, true},
		{"followers, not a follower", quoteDecision{Published: true, Policy: model.QuotePolicyFollowers}, false},
		{"followers, a blocked follower", quoteDecision{Published: true, Policy: model.QuotePolicyFollowers, Follower: true, Blocked: true}, false},
		{"just me", quoteDecision{Published: true, Policy: model.QuotePolicyNobody}, false},
		{"just me, quoting myself", quoteDecision{Published: true, Policy: model.QuotePolicyNobody, SelfQuote: true}, true},
		{"unpublished", quoteDecision{Published: false, Policy: model.QuotePolicyEveryone}, false},
		{"unpublished, quoting myself", quoteDecision{Published: false, SelfQuote: true}, false},
		{"an unknown policy", quoteDecision{Published: true, Policy: "friends"}, false},
	}

	for _, test := range cases {
		require.Equal(t, test.expected, test.decision.approves(), test.name)
	}
}

// TestQuotePostMatches requires the loaded quote post to be the one requested, by the requester, quoting the post
func TestQuotePostMatches(t *testing.T) {

	const alice = "https://remote.example/users/alice"
	streamURL := quoteTestHost + "/abc"
	request := QuoteRequest{ID: alice + "/quote_requests/1", QuoterActorID: alice, ObjectID: streamURL, InstrumentID: alice + "/statuses/1"}

	post := func(values mapof.Any) streams.Document {
		base := mapof.Any{"id": alice + "/statuses/1", "type": "Note", "attributedTo": alice}
		for key, value := range values {
			base[key] = value
		}
		return streams.NewDocument(base)
	}

	require.True(t, quotePostMatches(post(mapof.Any{"quote": streamURL}), request, streamURL))
	require.True(t, quotePostMatches(post(mapof.Any{"_misskey_quote": streamURL}), request, streamURL), "the compatible properties count")
	require.False(t, quotePostMatches(post(mapof.Any{"quote": quoteTestHost + "/other"}), request, streamURL), "quotes another post")
	require.False(t, quotePostMatches(post(mapof.Any{"quote": streamURL, "attributedTo": "https://remote.example/users/bob"}), request, streamURL), "written by someone else")
	require.False(t, quotePostMatches(post(mapof.Any{"quote": streamURL, "id": alice + "/statuses/2"}), request, streamURL), "not the post requested")
}

// TestQuoteURLs reads FEP-044f's quote first, then the compatible properties and FEP-e232 links, once each
func TestQuoteURLs(t *testing.T) {

	const quoted = "https://remote.example/statuses/9"

	document := streams.NewDocument(mapof.Any{
		"id":             "https://remote.example/statuses/10",
		"quote":          quoted,
		"quoteUrl":       quoted,
		"quoteUri":       quoted,
		"_misskey_quote": quoted,
		"tag": []any{
			mapof.Any{"type": "Hashtag", "name": "#x", "href": "https://remote.example/tags/x"},
			mapof.Any{"type": "Link", "rel": "https://misskey-hub.net/ns#_misskey_quote", "href": "https://other.example/statuses/3"},
		},
	})

	require.Equal(t, []string{quoted, "https://other.example/statuses/3"}, QuoteURLs(document))

	// An embedded quote is read by its id
	embedded := streams.NewDocument(mapof.Any{"quote": mapof.Any{"id": quoted, "type": "Note"}})
	require.Equal(t, []string{quoted}, QuoteURLs(embedded))

	require.Empty(t, QuoteURLs(streams.NewDocument(mapof.Any{"id": "https://remote.example/statuses/11"})))
}

// TestQuoteAnswers_WireShape pins the Accept, the Reject, the stamp, and the Delete that revokes it.  None of them
// embeds the quote post or the quoted post: each names them by id.
func TestQuoteAnswers_WireShape(t *testing.T) {

	const alice = "https://remote.example/users/alice"
	author := quoteTestHost + "/@" + primitive.NewObjectID().Hex()
	streamURL := quoteTestHost + "/" + primitive.NewObjectID().Hex()

	request := QuoteRequest{ID: alice + "/quote_requests/1", QuoterActorID: alice, ObjectID: streamURL, InstrumentID: alice + "/statuses/1"}

	stamp := model.NewQuoteAuthorization()
	stamp.QuoteURI = request.InstrumentID
	stamp.TargetURL = streamURL
	stampURL := stamp.URL(author)
	require.Equal(t, author+"/pub/quoteAuthorizations/"+stamp.QuoteAuthorizationID.Hex(), stampURL)

	stampJSON := stamp.JSONLD(author)
	require.Equal(t, mapof.Any{
		"@context":          model.QuoteAuthorizationContext(),
		"id":                stampURL,
		"type":              "QuoteAuthorization",
		"attributedTo":      author,
		"interactingObject": request.InstrumentID,
		"interactionTarget": streamURL,
	}, stampJSON)

	accept := QuoteAcceptJSONLD(author, request, stampURL)
	require.Equal(t, "Accept", accept.GetString("type"))
	require.Equal(t, stampURL, accept.GetString("result"))
	require.Equal(t, []string{alice}, accept["to"])
	require.Equal(t, mapof.Any{"id": request.ID, "type": "QuoteRequest", "actor": alice, "object": streamURL, "instrument": request.InstrumentID}, accept["object"])

	reject := QuoteRejectJSONLD(author, request)
	require.Equal(t, "Reject", reject.GetString("type"))
	require.Equal(t, []string{alice}, reject["to"])
	require.NotContains(t, reject, "result")

	remove := QuoteAuthorizationDeleteJSONLD(author, stampJSON, alice)
	require.Equal(t, "Delete", remove.GetString("type"))
	require.Equal(t, stampURL+"#delete", remove.GetString("id"))
	require.NotContains(t, remove["object"], "@context")
	require.Equal(t, []string{alice}, remove["to"])
	require.Equal(t, []string{vocab.NamespacePublic, author + "/pub/followers"}, remove["cc"], "the quoted author's followers hear of the revocation too")

	// Nothing any of them carries is a document: every reference is a string
	for _, document := range []mapof.Any{stampJSON, accept, reject, remove} {
		encoded, err := json.Marshal(document)
		require.NoError(t, err)
		require.NotContains(t, string(encoded), "content", "no answer carries what a post says")
	}
}
