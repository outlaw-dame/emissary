package asnormalizer

import (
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
