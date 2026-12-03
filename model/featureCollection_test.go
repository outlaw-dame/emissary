package model

import (
	"encoding/json"
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/schema"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// newFeatureTestUser returns a public User with a stable id on a test host
func newFeatureTestUser(accountType string) User {
	user := NewUser()
	user.UserID = primitive.NilObjectID
	user.ProfileURL = "https://local.example/@000000000000000000000001"
	user.Username = "paper"
	user.DisplayName = "The Paper"
	user.AccountType = accountType
	user.IsPublic = true
	return user
}

// asJSON round-trips a document through JSON, as a peer reads it
func asJSON(t *testing.T, value any) map[string]any {
	t.Helper()
	encoded, err := json.Marshal(value)
	require.NoError(t, err)
	result := map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &result))
	return result
}

// TestFeatureAuthorization_JSONLD pins the stamp's shape to FEP-7aa9's "Verification" section
func TestFeatureAuthorization_JSONLD(t *testing.T) {

	authorization := NewFeatureAuthorization()
	authorization.FeatureAuthorizationID, _ = primitive.ObjectIDFromHex("65a000000000000000000001")
	authorization.CollectionID = "https://remote.example/users/alice/featured/23"

	document := asJSON(t, authorization.JSONLD("https://local.example/@000000000000000000000002"))

	require.Equal(t, "https://local.example/@000000000000000000000002/pub/featureAuthorizations/65a000000000000000000001", document["id"])
	require.Equal(t, "FeatureAuthorization", document["type"])
	require.Equal(t, "https://remote.example/users/alice/featured/23", document["interactingObject"])
	require.Equal(t, "https://local.example/@000000000000000000000002", document["interactionTarget"])

	context := document["@context"].([]any)
	require.Equal(t, vocab.ContextTypeActivityStreams, context[0])
	require.Contains(t, context, ContextFeaturedCollections)

	// No URL for a User with no actor
	require.Equal(t, "", authorization.URL(""))
}

// TestRecommendsCollection_JSONLD pins the FeaturedCollection and FeaturedItem shapes to FEP-7aa9's
// "Representation" section
func TestRecommendsCollection_JSONLD(t *testing.T) {

	owner := newFeatureTestUser(AccountTypeWriter)
	owner.RecommendsName = "Who we read"
	owner.RecommendsSummary = "Writers we like"

	items := []FeaturedItem{{
		ID:                   owner.ActivityPubRecommendsCollectionURL() + "#1",
		FeaturedObject:       "https://remote.example/users/jim",
		FeatureAuthorization: "https://remote.example/users/jim/stamps/21",
		Published:            1755173571000,
	}}

	document := asJSON(t, owner.RecommendsCollectionJSONLD(items))

	require.Equal(t, "https://local.example/@000000000000000000000001/pub/featuredCollections/recommends", document["id"])
	require.Equal(t, "FeaturedCollection", document["type"])
	require.Equal(t, "Who we read", document["name"])
	require.Equal(t, "Writers we like", document["summary"])
	require.Equal(t, owner.ActivityPubURL(), document["attributedTo"])
	require.Equal(t, float64(1), document["totalItems"])
	require.Contains(t, document["@context"], ContextFeaturedCollections)

	orderedItems := document["orderedItems"].([]any)
	require.Len(t, orderedItems, 1)

	item := orderedItems[0].(map[string]any)
	require.Equal(t, "FeaturedItem", item["type"])
	require.Equal(t, owner.ActivityPubRecommendsCollectionURL()+"#1", item["id"])
	require.Equal(t, "https://remote.example/users/jim", item["featuredObject"])
	require.Equal(t, "https://remote.example/users/jim/stamps/21", item["featureAuthorization"])
	require.Equal(t, "2025-08-14T12:12:51Z", item["published"])
	require.NotContains(t, item, "object", "an item names its actor as featuredObject, never object")

	// A list with no name is still named, and an empty list is an empty orderedItems, never null
	owner.RecommendsName = ""
	owner.RecommendsSummary = ""
	empty := asJSON(t, owner.RecommendsCollectionJSONLD(nil))
	require.Equal(t, "Recommends", empty["name"])
	require.NotContains(t, empty, "summary")
	require.Equal(t, []any{}, empty["orderedItems"])
}

// TestFeaturedCollections_JSONLD names the Recommends list only while it has a federated item
func TestFeaturedCollections_JSONLD(t *testing.T) {

	owner := newFeatureTestUser(AccountTypeWriter)

	document := asJSON(t, owner.FeaturedCollectionsJSONLD())
	require.Equal(t, "https://local.example/@000000000000000000000001/pub/featuredCollections", document["id"])
	require.Equal(t, "Collection", document["type"])
	require.Equal(t, []any{}, document["items"])

	owner.HasFeaturedCollection = true
	document = asJSON(t, owner.FeaturedCollectionsJSONLD())
	require.Equal(t, []any{owner.ActivityPubRecommendsCollectionURL()}, document["items"])
	require.Equal(t, float64(1), document["totalItems"])

	// A standard account never lists one, whatever the flag says
	standard := newFeatureTestUser(AccountTypeStandard)
	standard.HasFeaturedCollection = true
	require.Equal(t, []any{}, asJSON(t, standard.FeaturedCollectionsJSONLD())["items"])
}

// TestUser_FeaturedCollectionsProperty adds featuredCollections to a publication's actor only while it has a
// federated item, and leaves every other actor byte-for-byte unchanged
func TestUser_FeaturedCollectionsProperty(t *testing.T) {

	for _, accountType := range []string{AccountTypeStandard, AccountTypeWriter} {

		user := newFeatureTestUser(accountType)
		before, err := json.Marshal(user.GetJSONLD())
		require.NoError(t, err)
		require.NotContains(t, string(before), PropertyFeaturedCollections, accountType)

		user.HasFeaturedCollection = true
		after, err := json.Marshal(user.GetJSONLD())
		require.NoError(t, err)

		if accountType == AccountTypeStandard {
			require.Equal(t, string(before), string(after), "a standard account's actor never changes")
			continue
		}

		document := asJSON(t, user.GetJSONLD())
		require.Equal(t, user.ActivityPubFeaturedCollectionsURL(), document[PropertyFeaturedCollections])

		// The term is declared inline, so no JSON-LD reader has to fetch FEP-7aa9's context to read the actor
		// (The consent signals' terms are appended after it, so look for the entry that defines it.)
		context := document["@context"].([]any)
		var term map[string]any
		for _, entry := range context {
			if entry, ok := entry.(map[string]any); ok && entry[PropertyFeaturedCollections] != nil {
				term = entry
			}
		}
		require.NotNil(t, term)
		require.Equal(t, NamespaceFeaturedCollections+PropertyFeaturedCollections, term[PropertyFeaturedCollections].(map[string]any)["@id"])
		require.NotContains(t, context, ContextFeaturedCollections)
	}
}

// TestFeaturePolicyOf reads interactionPolicy.canFeature as FEP-7aa9 describes it
func TestFeaturePolicyOf(t *testing.T) {

	const actorID = "https://remote.example/users/bob"

	read := func(policy any) string {
		actor := mapof.Any{"id": actorID, "type": "Person"}
		if policy != nil {
			actor["interactionPolicy"] = mapof.Any{"canFeature": policy}
		}
		return FeaturePolicyOf(streams.NewDocument(actor))
	}

	// RULE: No policy is missing consent
	require.Equal(t, FeaturePolicyNone, read(nil))

	// The public, in each of its three spellings
	for _, public := range []any{vocab.NamespaceActivityStreamsPublic, vocab.NamespaceASPublic, "Public", []any{"https://remote.example/users/bob/followers", vocab.NamespaceActivityStreamsPublic}} {
		require.Equal(t, FeaturePolicyPublic, read(mapof.Any{"automaticApproval": public}), public)
	}

	// Only the actor itself: an explicit "never"
	require.Equal(t, FeaturePolicySelfOnly, read(mapof.Any{"automaticApproval": []any{actorID}}))
	require.Equal(t, FeaturePolicySelfOnly, read(mapof.Any{"automaticApproval": actorID}))

	// Followers only, or manual approval only: not asked
	require.Equal(t, FeaturePolicyOther, read(mapof.Any{"automaticApproval": []any{actorID + "/followers"}}))
	require.Equal(t, FeaturePolicyOther, read(mapof.Any{"manualApproval": []any{vocab.NamespaceActivityStreamsPublic}}))

	// An empty policy is, under JSON-LD, no policy at all (FEP-7aa9's reason for never publishing one)
	require.Equal(t, FeaturePolicyNone, read(mapof.Any{}))
}

// TestUser_CanFeature_ReadsAsPolicy closes the loop: what a User publishes reads back as the policy this server
// asks by, so a remote server reading our actor asks exactly the Users who would accept
func TestUser_CanFeature_ReadsAsPolicy(t *testing.T) {

	user := newFeatureTestUser(AccountTypeStandard)
	require.Equal(t, FeaturePolicySelfOnly, FeaturePolicyOf(streams.NewDocument(asJSON(t, user.GetJSONLD()))))

	user.IsDiscoverable = true
	require.Equal(t, FeaturePolicyPublic, FeaturePolicyOf(streams.NewDocument(asJSON(t, user.GetJSONLD()))))
}

// TestRecommendation_FeatureFieldsValidate saves a row in every consent state, including the empty one every
// older row holds
func TestRecommendation_FeatureFieldsValidate(t *testing.T) {

	for _, state := range []string{FeatureStateNone, FeatureStatePending, FeatureStateAuthorized, FeatureStateRefused} {
		row := NewRecommendation()
		row.UserID = primitive.NewObjectID()
		row.ActorID = "https://remote.example/users/bob"
		row.FeatureState = state

		if state != FeatureStateNone {
			row.FeatureRequestID = "https://local.example/@000000000000000000000001/pub/featuredCollections/recommends/requests/1"
		}

		if state == FeatureStateAuthorized {
			row.FeatureAuthorization = "https://remote.example/users/bob/stamps/1"
		}

		_, err := schema.New(RecommendationSchema()).Validate(&row)
		require.NoError(t, err, state)
	}

	row := NewRecommendation()
	row.UserID = primitive.NewObjectID()
	row.ActorID = "https://remote.example/users/bob"
	row.FeatureState = "MAYBE"
	_, err := schema.New(RecommendationSchema()).Validate(&row)
	require.Error(t, err)

	// The view's three states
	row.FeatureState = FeatureStatePending
	require.True(t, row.IsFeaturePending())
	row.FeatureState = FeatureStateRefused
	require.True(t, row.IsFeatureRefused())
	row.FeatureState = FeatureStateAuthorized
	require.False(t, row.IsFeatureAuthorized(), "AUTHORIZED without a stamp is never federated")
	row.FeatureAuthorization = "https://remote.example/users/bob/stamps/1"
	require.True(t, row.IsFeatureAuthorized())
}
