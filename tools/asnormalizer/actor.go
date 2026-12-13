package asnormalizer

import (
	"slices"
	"strings"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/convert"
)

// propertyManuallyApprovesFollowers is the ActivityPub "manuallyApprovesFollowers" property, which
// hannibal's vocabulary does not name.
const propertyManuallyApprovesFollowers = "manuallyApprovesFollowers"

// propertyAccountType is the account type an Emissary server publishes (model.AccountTypeProperty; tools
// packages may not import model's constants for this, so the name is repeated and a test pins them together)
const propertyAccountType = "accountType"

// propertyMovedTo is the ActivityPub "movedTo" property: the account this one has moved to
const propertyMovedTo = "movedTo"

// propertyAlsoKnownAs is the ActivityPub "alsoKnownAs" property: the other accounts this one says are also its own.
// A Move is honored only when the new account lists the old one here, so it must survive normalization.
const propertyAlsoKnownAs = "alsoKnownAs"

// alsoKnownAsMaxValues bounds how many aliases are kept.  Real accounts list a handful; the list is remote data.
const alsoKnownAsMaxValues = 16

// propertyFeaturedTags is Mastodon's "featuredTags" collection of the account's featured hashtags
const propertyFeaturedTags = "featuredTags"

// actorFlagProperties are the boolean consent and state flags an actor may publish.  Each is kept when
// present, TRUE or FALSE, and left out when absent.
var actorFlagProperties = []string{
	vocab.PropertyTootDiscoverable,
	vocab.PropertyTootIndexable,
	"suspended",
	"memorial",
}

// propertyInteractionPolicy is the interaction policy an actor publishes (GoToSocial's vocabulary, which
// Mastodon 4.6 uses for Collections): who may do what to it without asking.  Only canFeature is kept.
const propertyInteractionPolicy = "interactionPolicy"

// propertyCanFeature is the part of an interaction policy that says who may feature the account in a
// Collection (FEP-7aa9): automaticApproval lists who may do it at once, manualApproval who may ask
const propertyCanFeature = "canFeature"

// interactionPolicyMaxValues bounds how many entries of each approval list are kept
const interactionPolicyMaxValues = 16

// actorLanguageMapProperties are the language maps of an actor's text that are kept, as maps of strings
var actorLanguageMapProperties = []string{"summaryMap", "nameMap"}

// languageMap returns a language map's string values, dropping anything that is not a string
func languageMap(value streams.Document) map[string]string {

	result := make(map[string]string)

	for language, text := range value.Map() {
		if text, isString := text.(string); isString {
			result[language] = text
		}
	}

	return result
}

// alsoKnownAs returns the web addresses an actor lists as its other accounts.  The value may be one address or a list,
// and an entry may be an address or an object with an id.  Anything else is dropped, as are repeats.  Only the
// first alsoKnownAsMaxValues entries are looked at, whether or not they are kept.
func alsoKnownAs(value streams.Document) []string {

	result := make([]string, 0, 2)

	examined := 0

	for alias := range value.Range() {

		if examined >= alsoKnownAsMaxValues {
			break
		}

		examined++

		address := alias.ID()

		if address == "" && alias.IsString() {
			address = alias.String()
		}

		if (strings.HasPrefix(address, "https://") || strings.HasPrefix(address, "http://")) && !slices.Contains(result, address) {
			result = append(result, address)
		}
	}

	return result
}

// Actor normalizes an Actor document
func Actor(document streams.Document) map[string]any {

	result := map[string]any{

		// Profile
		vocab.PropertyType:              document.Type(),
		vocab.PropertyID:                document.ID(),
		vocab.PropertyName:              document.Name(),
		vocab.PropertyPreferredUsername: document.PreferredUsername(),
		vocab.PropertySummary:           document.Summary(),
		vocab.PropertyImage:             Image(document.Image()),
		vocab.PropertyIcon:              Image(document.Icon()),
		vocab.PropertyTag:               Tags(document.Tag()),
		vocab.PropertyURL:               document.URL(),
		vocab.PropertyEndpoints:         document.Endpoints().Value(),

		// Collections
		vocab.PropertyAttachment: document.Attachment().Value(),
		vocab.PropertyInbox:      document.Inbox().String(),
		vocab.PropertyOutbox:     document.Outbox().Value(), // using raw outbox value because RSS feeds stuff data in here.
		vocab.PropertyLiked:      document.Liked().String(),
		vocab.PropertyFeatured:   document.Featured().String(),
		vocab.PropertyFollowers:  document.Followers().String(),
		vocab.PropertyFollowing:  document.Following().String(),
		vocab.PropertyPublicKey:  document.PublicKey().Value(),
	}

	// When the account was created, and whether it approves followers by hand
	if published := document.Published(); !published.IsZero() {
		result[vocab.PropertyPublished] = published
	}

	if document.Get(propertyManuallyApprovesFollowers).Bool() {
		result[propertyManuallyApprovesFollowers] = true
	}

	// Consent and account state, kept whenever the actor publishes them, FALSE included.  An absent flag
	// stays absent, because "this software publishes no such flag" and "this account said no" are read
	// differently (service.RemoteProfile), and a stored FALSE would turn the first into the second.
	// The key is looked up in the map itself, because hannibal reads a FALSE value as nil.
	documentMap := document.Map()

	for _, property := range actorFlagProperties {
		if value, exists := documentMap[property]; exists && (value != nil) {
			result[property] = convert.Bool(value)
		}
	}

	if movedTo := document.Get(propertyMovedTo).String(); movedTo != "" {
		result[propertyMovedTo] = movedTo
	}

	// The accounts this one says are also its own, as plain addresses (a Move needs them to agree)
	if aliases := alsoKnownAs(document.Get(propertyAlsoKnownAs)); len(aliases) > 0 {
		result[propertyAlsoKnownAs] = aliases
	}

	// Mastodon's featured hashtags: the collection's URL, or the collection itself when it is embedded
	if featuredTags := document.Get(propertyFeaturedTags); featuredTags.IsString() || featuredTags.IsMap() {
		result[propertyFeaturedTags] = featuredTags.Value()
	}

	// The Emissary account type, which Emissary publishes under the plain key (the sanitizer strips "emissary:")
	if accountType := document.Get(propertyAccountType); accountType.IsString() {
		if value := accountType.String(); value != "" {
			result[propertyAccountType] = value
		}
	}

	// Language maps of the bio and display name, which opt-out markers may be written in
	for _, property := range actorLanguageMapProperties {
		if value := document.Get(property); value.IsMap() {
			result[property] = languageMap(value)
		}
	}

	// Who may feature the account in a Collection, kept only when the actor publishes it
	if canFeature := canFeaturePolicy(document.Get(propertyInteractionPolicy).Get(propertyCanFeature)); canFeature != nil {
		result[propertyInteractionPolicy] = map[string]any{propertyCanFeature: canFeature}
	}

	// Search and AI-use consent (FEP-268d searchableBy, FEP-5e53 xRobotsTag and SPC)
	applyConsentSignals(document, result)

	// Cryptography
	if publicKey := document.PublicKey(); publicKey.NotNil() {
		result[vocab.PropertyPublicKey] = map[string]any{
			vocab.PropertyID:           publicKey.ID(),
			vocab.PropertyPublicKeyPEM: publicKey.PublicKeyPEM(),
		}
	}

	// Migration Data
	if migration := document.Get(vocab.PropertyMigration); migration.NotNil() {
		result[vocab.PropertyMigration] = convert.MapOfString(migration.Value())
	}

	// MLS KeyPackages
	if keyPackages := document.MLSKeyPackages(); keyPackages.NotNil() {
		result[vocab.PropertyMLSKeyPackages] = document.MLSKeyPackages().Value()
	}

	return result
}

// ActorSummary normalizes an Actor document to be embedded in other documents
func ActorSummary(document streams.Document) map[string]any {

	result := map[string]any{

		// Profile
		vocab.PropertyType:              document.Type(),
		vocab.PropertyID:                document.ID(),
		vocab.PropertyName:              document.Name(),
		vocab.PropertyPreferredUsername: document.PreferredUsername(),
		vocab.PropertySummary:           document.Summary(),
		vocab.PropertyImage:             Image(document.Image()),
		vocab.PropertyIcon:              Image(document.Icon()),
		vocab.PropertyTag:               Tags(document.Tag()),
		vocab.PropertyURL:               document.URL(),
	}

	return result
}

// canFeaturePolicy returns a canFeature policy as its two approval lists of IDs, or nil when the value is
// not an embedded object.  Each list keeps its strings (and the ids of embedded objects), at most
// interactionPolicyMaxValues of them, and is left out when it has none.
func canFeaturePolicy(value streams.Document) map[string]any {

	if !value.IsMap() {
		return nil
	}

	result := make(map[string]any)

	for _, property := range []string{"automaticApproval", "manualApproval"} {

		values := make([]string, 0)

		for item := range value.Get(property).Range() {

			// RULE: Only a string or an embedded object's id is read.  Getting the id of a string returns the
			// string itself, with no request.
			if id := item.ID(); id != "" {
				values = append(values, id)
			}

			if len(values) == interactionPolicyMaxValues {
				break
			}
		}

		if len(values) > 0 {
			result[property] = values
		}
	}

	return result
}
