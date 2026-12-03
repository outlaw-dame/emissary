package model

import (
	"testing"

	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/schema"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// searchScopeFixture returns a searchable author and one of their public outbox posts
func searchScopeFixture() (User, Stream) {

	author := NewUser()
	author.ProfileURL = "https://example.test/@alice"
	author.IsIndexable = true

	stream := searchConsentStream()
	stream.NavigationID = StreamNavigationProfile
	stream.AttributedTo.UserID = author.UserID
	stream.AttributedTo.ProfileURL = author.ProfileURL

	return author, stream
}

// TestStreamSearchScope_Capping never lets a Stream's scope be wider than its author's default or its audience
func TestStreamSearchScope_Capping(t *testing.T) {

	author, stream := searchScopeFixture()

	// A searchable author: the stored scope decides, and "inherit" is the default
	for stored, expected := range map[string]string{
		SearchScopeInherit:   SearchScopePublic,
		SearchScopePublic:    SearchScopePublic,
		SearchScopeFollowers: SearchScopeFollowers,
		SearchScopeNone:      SearchScopeNone,
		"unknown":            SearchScopeNone,
	} {
		stream.SearchScope = stored
		require.Equal(t, expected, StreamSearchScope(&stream, &author), stored)
	}

	// An author who does not consent caps everything at none, "public" included
	author.IsIndexable = false
	for _, stored := range SearchScopes() {
		stream.SearchScope = stored
		require.Equal(t, SearchScopeNone, StreamSearchScope(&stream, &author), stored)
	}

	// A Stream anonymous visitors cannot see is never searchable, whatever is stored
	author.IsIndexable = true
	stream.DefaultAllow = Permissions{}
	stream.SearchScope = SearchScopePublic
	require.Equal(t, SearchScopeNone, StreamSearchScope(&stream, &author))

	// A missing author fails closed
	stream = searchConsentStream()
	require.Equal(t, SearchScopeNone, StreamSearchScope(&stream, nil))
}

// TestStreamIsSearchable_SearchScope keeps a narrowed post out of local search and search engines
func TestStreamIsSearchable_SearchScope(t *testing.T) {

	author, stream := searchScopeFixture()

	for scope, expected := range map[string]bool{
		SearchScopeInherit:   true,
		SearchScopePublic:    true,
		SearchScopeFollowers: false,
		SearchScopeNone:      false,
	} {
		stream.SearchScope = scope
		require.Equal(t, expected, StreamIsSearchable(&stream, &author), scope)
		require.Equal(t, expected, StreamSearchScopeAllowsPublic(&stream), scope)
	}

	// A website page (no author whose consent applies) is judged by publication and sharing alone
	page := searchConsentStream()
	page.SearchScope = SearchScopeNone
	require.True(t, StreamIsSearchable(&page, nil))
}

// TestStreamSearchableBy publishes a Stream's own searchableBy only when it differs from what it would
// inherit from its author's actor, and never an empty list
func TestStreamSearchableBy(t *testing.T) {

	author, stream := searchScopeFixture()
	followers := author.ActivityPubFollowersURL()

	// A public post that follows its author's default inherits: nothing is published
	require.Nil(t, StreamSearchableBy(&stream, &author))

	stream.SearchScope = SearchScopePublic
	require.Nil(t, StreamSearchableBy(&stream, &author), "public is the default here")

	// Narrower scopes name the followers or the author
	stream.SearchScope = SearchScopeFollowers
	require.Equal(t, []string{followers}, StreamSearchableBy(&stream, &author))

	stream.SearchScope = SearchScopeNone
	require.Equal(t, []string{author.ProfileURL}, StreamSearchableBy(&stream, &author))

	// An author who does not consent: every public post inherits the actor's placeholder
	author.IsIndexable = false
	for _, scope := range SearchScopes() {
		stream.SearchScope = scope
		require.Nil(t, StreamSearchableBy(&stream, &author), scope)
	}

	// A post that is not public names its author, whatever the actor says, so it never inherits the public
	author.IsIndexable = true
	stream.SearchScope = SearchScopeInherit
	stream.DefaultAllow = Permissions{}
	require.Equal(t, []string{author.ProfileURL}, StreamSearchableBy(&stream, &author))

	// An author who cannot be loaded fails closed to the author alone
	_, stream = searchScopeFixture()
	require.Equal(t, []string{author.ProfileURL}, StreamSearchableBy(&stream, nil))

	// No attributedTo: nothing to name, so nothing is published (never [])
	stream.AttributedTo.ProfileURL = ""
	require.Nil(t, StreamSearchableBy(&stream, &author))
}

// TestStreamConsentSignalsJSONLD writes a User's post's signals, nothing for a website page, and fails closed
func TestStreamConsentSignalsJSONLD(t *testing.T) {

	author, stream := searchScopeFixture()

	// Defaults: inherits searchableBy, refuses AI training
	signals := StreamConsentSignalsJSONLD(&stream, &author)
	require.NotContains(t, signals, PropertySearchableBy, "inherits the actor's value")
	require.Equal(t, "noai, noimageai", signals[PropertyXRobotsTag])
	require.NotContains(t, signals, PropertySPC)

	// An author who allows training, with a public scope: nothing to say
	author.AllowAITraining = true
	require.Nil(t, StreamConsentSignalsJSONLD(&stream, &author))

	// A narrowed scope, and SPC
	stream.SearchScope = SearchScopeFollowers
	author.PrivacyOptOut = true
	signals = StreamConsentSignalsJSONLD(&stream, &author)
	require.Equal(t, []string{author.ActivityPubFollowersURL()}, signals[PropertySearchableBy])
	require.Equal(t, 1, signals[PropertySPC])
	require.Equal(t, "noindex", signals[PropertyXRobotsTag], "a narrowed post says noindex, as its page does")

	// A post that is not public says noindex, whatever its author's default
	stream.SearchScope = SearchScopeInherit
	stream.DefaultAllow = Permissions{}
	require.Equal(t, "noindex", StreamConsentSignalsJSONLD(&stream, &author)[PropertyXRobotsTag])
	_, stream = searchScopeFixture()
	stream.SearchScope = SearchScopeFollowers

	// An author who is not searchable adds noindex
	author.IsIndexable = false
	require.Equal(t, "noindex", StreamConsentSignalsJSONLD(&stream, &author)[PropertyXRobotsTag])

	// No author: closed on every count
	signals = StreamConsentSignalsJSONLD(&stream, nil)
	require.Equal(t, []string{author.ProfileURL}, signals[PropertySearchableBy])
	require.Equal(t, "noindex, noai, noimageai", signals[PropertyXRobotsTag])

	// A website page carries none of them, whoever wrote it
	page := searchConsentStream()
	page.AttributedTo.UserID = primitive.NewObjectID()
	page.AttributedTo.ProfileURL = author.ProfileURL
	page.SearchScope = SearchScopeNone
	require.Nil(t, StreamConsentSignalsJSONLD(&page, &author))

	// Applied to an object document, the terms are declared and searchableBy is never []
	_, stream = searchScopeFixture()
	stream.SearchScope = SearchScopeNone
	author.IsIndexable = true
	document := map[string]any{vocab.AtContext: []any{vocab.ContextTypeActivityStreams}}
	ApplyConsentSignals(document, StreamConsentSignalsJSONLD(&stream, &author))
	decoded := asJSONMap(t, document)
	require.Equal(t, []any{author.ProfileURL}, decoded[PropertySearchableBy])
	iri, _ := expandTerm(t, decoded[vocab.AtContext].([]any), PropertySearchableBy)
	require.Equal(t, "http://fedibird.com/ns#searchableBy", iri)
}

// TestStream_SearchScopeAccessor reads and writes searchScope through the schema, and refuses other values
func TestStream_SearchScopeAccessor(t *testing.T) {

	stream := NewStream()
	streamSchema := schema.New(StreamSchema())

	require.NoError(t, streamSchema.Set(&stream, "searchScope", SearchScopeFollowers))
	require.Equal(t, SearchScopeFollowers, stream.SearchScope)

	require.Error(t, streamSchema.Set(&stream, "searchScope", "everyone"), "only the four scopes")
}
