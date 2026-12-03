package model

import (
	"time"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
)

// FEP-7aa9 (Featured Collections) vocabulary.  Mastodon 4.6 implements both sides; the WordPress ActivityPub
// plugin implements the receiving side only.  The rules for using it are in service/AGENTS.md.

// ContextFeaturedCollections is FEP-7aa9's JSON-LD context, which the documents defined by the FEP carry
const ContextFeaturedCollections = "https://w3id.org/fep/7aa9"

// NamespaceFeaturedCollections is the IRI prefix of every FEP-7aa9 term
const NamespaceFeaturedCollections = "https://w3id.org/fep/7aa9#"

// ObjectTypeFeaturedCollection is a curated OrderedCollection of FeaturedItems
const ObjectTypeFeaturedCollection = "FeaturedCollection"

// ObjectTypeFeaturedItem is one entry of a FeaturedCollection
const ObjectTypeFeaturedItem = "FeaturedItem"

// ObjectTypeFeatureAuthorization is the "stamp" an actor's server hosts to prove that it consented to being
// featured in one collection
const ObjectTypeFeatureAuthorization = "FeatureAuthorization"

// ActivityTypeFeatureRequest asks an actor to consent to being featured in a collection
const ActivityTypeFeatureRequest = "FeatureRequest"

// PropertyFeaturedCollections is the actor property that names the actor's FeaturedCollections
const PropertyFeaturedCollections = "featuredCollections"

// PropertyFeaturedObject is the FeaturedItem property that names the featured object (an actor id)
const PropertyFeaturedObject = "featuredObject"

// PropertyFeatureAuthorization is the FeaturedItem property that names the FeatureAuthorization (a URI)
const PropertyFeatureAuthorization = "featureAuthorization"

// PropertyFeaturedCollectionTopic is the FeaturedCollection property that names its main topic: one Hashtag
const PropertyFeaturedCollectionTopic = "topic"

// PropertyInteractingObject is the FeatureAuthorization property that names the collection
const PropertyInteractingObject = "interactingObject"

// PropertyInteractionTarget is the FeatureAuthorization property that names the featured actor
const PropertyInteractionTarget = "interactionTarget"

// FeaturedCollectionMaxItems is the most items a FeaturedCollection published here, or read from elsewhere,
// may hold (the FEP proposes 150; a Recommends list holds at most 100)
const FeaturedCollectionMaxItems = 150

// ContextFeaturedCollectionsTerm declares the one FEP-7aa9 term an actor document uses, inline, so a JSON-LD
// reader never has to fetch FEP-7aa9's context to expand an actor (see "The MLS @context is temporarily out of
// the User actor" in AGENTS.md for what a remote context can cost).
var ContextFeaturedCollectionsTerm = map[string]any{
	PropertyFeaturedCollections: map[string]any{"@id": NamespaceFeaturedCollections + PropertyFeaturedCollections, "@type": "@id"},
}

/******************************************
 * Feature consent on a Recommends row
 ******************************************/

// FeatureStateNone means the recommended account was never asked: it is local and not yet decided, or remote
// and publishes no public canFeature policy.  Such a row is shown on the Qwerty profile under the usual rules,
// and is never federated.
const FeatureStateNone = ""

// FeatureStatePending means a FeatureRequest was sent and no answer has arrived
const FeatureStatePending = "PENDING"

// FeatureStateAuthorized means the account consented: the row holds a verified FeatureAuthorization URL, and the
// row is federated as a FeaturedItem
const FeatureStateAuthorized = "AUTHORIZED"

// FeatureStateRefused means the account declined (a Reject, or a policy that names only itself), or revoked an
// authorization it had given
const FeatureStateRefused = "REFUSED"

/******************************************
 * Policies
 ******************************************/

// FeaturePolicyNone means the actor publishes no interactionPolicy.canFeature, which FEP-7aa9 reads as missing
// consent: never ask, never add
const FeaturePolicyNone = ""

// FeaturePolicyPublic means the actor lets anyone feature it automatically (automaticApproval names the public)
const FeaturePolicyPublic = "PUBLIC"

// FeaturePolicySelfOnly means the actor names only itself: an explicit "never feature me"
const FeaturePolicySelfOnly = "SELF"

// FeaturePolicyOther means any other policy (followers only, manual approval only, a list of actors).  This
// server does not ask such an actor.
const FeaturePolicyOther = "OTHER"

// FeaturePolicyOf reads who may feature an actor, from its interactionPolicy.canFeature.  The public may be
// spelled three ways, as FEP-7aa9 says.
func FeaturePolicyOf(actor streams.Document) string {

	policy := actor.Get(vocab.PropertyInteractionPolicy).Get(PropertyCanFeature)

	if !policy.IsMap() {
		return FeaturePolicyNone
	}

	automatic := make([]string, 0, 4)

	for item := range policy.Get(vocab.PropertyAutomaticApproval).Range() {
		automatic = append(automatic, item.ID())
	}

	for _, value := range automatic {
		if IsPublicAudience(value) {
			return FeaturePolicyPublic
		}
	}

	if (len(automatic) == 1) && (automatic[0] == actor.ID()) && (actor.ID() != "") {
		return FeaturePolicySelfOnly
	}

	return FeaturePolicyOther
}

// IsPublicAudience returns TRUE for any of the three spellings of the ActivityStreams public collection
func IsPublicAudience(value string) bool {
	switch value {
	case vocab.NamespaceActivityStreamsPublic, vocab.NamespaceASPublic, "Public":
		return true
	}
	return false
}

/******************************************
 * FeaturedCollection documents
 ******************************************/

// FeaturedItem is one entry of a FeaturedCollection as this server publishes it
type FeaturedItem struct {
	ID                   string // The item's own id (a fragment of the collection)
	FeaturedObject       string // The featured actor's id
	FeatureAuthorization string // The URL of the actor's FeatureAuthorization
	Published            int64  // Unix epoch MILLISECONDS when the item was added
}

// JSONLD returns the item as FEP-7aa9 describes it.  It carries featuredObject, never "object" (one example in
// the FEP uses "object"; the normative list and Mastodon use featuredObject).
func (item FeaturedItem) JSONLD() mapof.Any {

	result := mapof.Any{
		vocab.PropertyID:             item.ID,
		vocab.PropertyType:           ObjectTypeFeaturedItem,
		PropertyFeaturedObject:       item.FeaturedObject,
		PropertyFeatureAuthorization: item.FeatureAuthorization,
	}

	if item.Published > 0 {
		result[vocab.PropertyPublished] = time.UnixMilli(item.Published).UTC().Format(time.RFC3339)
	}

	return result
}

// ActivityPubFeaturedCollectionsURL returns the URL of this User's featuredCollections collection
func (user *User) ActivityPubFeaturedCollectionsURL() string {
	if user.ProfileURL == "" {
		return ""
	}
	return user.ActivityPubURL() + "/pub/featuredCollections"
}

// ActivityPubRecommendsCollectionURL returns the URL of the FeaturedCollection that publishes this User's
// Recommends list
func (user *User) ActivityPubRecommendsCollectionURL() string {
	if user.ProfileURL == "" {
		return ""
	}
	return user.ActivityPubFeaturedCollectionsURL() + "/" + FeaturedCollectionRecommends
}

// ActivityPubFeatureRequestURL returns the id of a FeatureRequest this User sends for its Recommends list
func (user *User) ActivityPubFeatureRequestURL(requestID string) string {
	return user.ActivityPubRecommendsCollectionURL() + "/requests/" + requestID
}

// ActivityPubFeatureAuthorizationURL returns the URL of a FeatureAuthorization this User granted
func (user *User) ActivityPubFeatureAuthorizationURL(featureAuthorizationID string) string {
	if user.ProfileURL == "" {
		return ""
	}
	return user.ActivityPubURL() + "/pub/featureAuthorizations/" + featureAuthorizationID
}

// FeaturedCollectionRecommends is the path segment of the one FeaturedCollection a User publishes today: their
// Recommends list
const FeaturedCollectionRecommends = "recommends"

// FeaturedCollectionsJSONLD returns this User's featuredCollections collection: a Collection naming the
// User's FeaturedCollections.  A publication with no federated item publishes none.
func (user *User) FeaturedCollectionsJSONLD() mapof.Any {

	items := []any{}

	if user.IsPublication() && user.HasFeaturedCollection {
		items = append(items, user.ActivityPubRecommendsCollectionURL())
	}

	return mapof.Any{
		vocab.AtContext:            []any{vocab.ContextTypeActivityStreams},
		vocab.PropertyID:           user.ActivityPubFeaturedCollectionsURL(),
		vocab.PropertyType:         vocab.CoreTypeCollection,
		vocab.PropertyTotalItems:   len(items),
		vocab.PropertyItems:        items,
		vocab.PropertyAttributedTo: user.ActivityPubURL(),
	}
}

// RecommendsCollectionJSONLD returns this User's Recommends list as a FeaturedCollection, with the provided
// items, which the caller has already limited to the accounts that consented.  It is built from the User and
// the items alone, so it reads nothing.
func (user *User) RecommendsCollectionJSONLD(items []FeaturedItem) mapof.Any {

	name := user.RecommendsName

	if name == "" {
		name = "Recommends"
	}

	orderedItems := make([]any, 0, len(items))

	for _, item := range items {
		orderedItems = append(orderedItems, item.JSONLD())
	}

	result := mapof.Any{
		vocab.AtContext:            []any{vocab.ContextTypeActivityStreams, ContextFeaturedCollections},
		vocab.PropertyID:           user.ActivityPubRecommendsCollectionURL(),
		vocab.PropertyType:         ObjectTypeFeaturedCollection,
		vocab.PropertyName:         name,
		vocab.PropertyAttributedTo: user.ActivityPubURL(),
		vocab.PropertyURL:          user.Host() + "/@" + user.Username,
		vocab.PropertyTotalItems:   len(orderedItems),
		vocab.PropertyOrderedItems: orderedItems,
	}

	if user.RecommendsSummary != "" {
		result[vocab.PropertySummary] = user.RecommendsSummary
	}

	// FEP-7aa9's `topic`: one Hashtag, written as Mastodon's FeaturedCollectionSerializer writes it.  A list with
	// no topic is published exactly as before the field existed.
	if topic := user.RecommendsTopicName(); topic != "" {
		result[vocab.AtContext] = []any{vocab.ContextTypeActivityStreams, ContextFeaturedCollections, ContextHashtag}
		result[PropertyFeaturedCollectionTopic] = map[string]any{
			vocab.PropertyType: "Hashtag",
			vocab.PropertyName: "#" + topic,
			vocab.PropertyHref: user.FeaturedTagURL(topic),
		}
	}

	return result
}
