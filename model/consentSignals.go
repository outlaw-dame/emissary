package model

import (
	"strings"

	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
)

// Consent signals that Emissary publishes on actors and objects, and reads from other servers.
//
//   - searchableBy (FEP-268d, first written by Fedibird and kmyblue): who may find an object in search.
//   - xRobotsTag (FEP-5e53): the value an X-Robots-Tag header would carry, such as "noai, noimageai".
//   - SPC (FEP-5e53): the author's Global Privacy Control ("do not sell or share"), as a Sec-GPC header.
//
// Every one of them is advisory: another server may ignore it, and nothing here can make it comply.
const (
	PropertySearchableBy = "searchableBy"
	PropertyXRobotsTag   = "xRobotsTag"
	PropertySPC          = "SPC"
)

// ContextConsentSignals declares the three terms inline.  Neither FEP publishes a context that a JSON-LD
// reader can load: FEP-268d's w3id context answers 404, and FEP-5e53 names only an example domain.  A
// remote context that fails to load breaks strict readers (Funkwhale refused every Emissary actor while
// one did), so the terms carry their own IRIs.  searchableBy uses Fedibird's IRI, which FEP-268d adopts
// and which Fedibird and kmyblue read; its values are ids (`@type: @id`).  xRobotsTag and SPC use the
// FEP's w3id namespace, as Emissary declares canFeature under FEP-7aa9's.
var ContextConsentSignals = map[string]any{
	PropertySearchableBy: map[string]any{"@id": "http://fedibird.com/ns#searchableBy", "@type": "@id"},
	PropertyXRobotsTag:   "https://w3id.org/fep/5e53#xRobotsTag",
	PropertySPC:          "https://w3id.org/fep/5e53#SPC",
}

// Robots directives (the values of an X-Robots-Tag header or a robots meta tag) that Emissary writes and reads
const (
	RobotsNoIndex   = "noindex"
	RobotsNoAI      = "noai"
	RobotsNoImageAI = "noimageai"
	RobotsNone      = "none"
)

// ContentUsageNoAITraining is the Content-Usage header value that refuses AI training
// (draft-ietf-aipref-attach, with the vocabulary of draft-ietf-aipref-vocab)
const ContentUsageNoAITraining = "train-ai=n"

// RobotsDirectives returns the robots directives for a page or an object: "noindex" when it may not be
// indexed, and "noai, noimageai" unless its author allows AI training.  It is empty when nothing is refused.
// The order is fixed, so a User's actor document (and its fingerprint) is deterministic.
func RobotsDirectives(indexable bool, allowAITraining bool) string {

	directives := make([]string, 0, 3)

	if !indexable {
		directives = append(directives, RobotsNoIndex)
	}

	if !allowAITraining {
		directives = append(directives, RobotsNoAI, RobotsNoImageAI)
	}

	return strings.Join(directives, ", ")
}

// ContentUsage returns the Content-Usage header value for content whose author does, or does not, allow
// AI training: empty when they allow it
func ContentUsage(allowAITraining bool) string {

	if allowAITraining {
		return ""
	}

	return ContentUsageNoAITraining
}

// ParseRobotsDirectives returns the directives in a robots value ("noai, noimageai", "NoIndex"), lowercased,
// in order, without repeats or blanks.  A directive scoped to one crawler ("googlebot: noindex") is kept
// as its directive alone, because a refusal addressed to any crawler is still a refusal.  At most
// robotsMaxDirectives are kept.
func ParseRobotsDirectives(value string) []string {

	result := make([]string, 0)

	for _, item := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' }) {

		item = strings.ToLower(strings.TrimSpace(item))

		if index := strings.LastIndex(item, ":"); index >= 0 {
			item = strings.TrimSpace(item[index+1:])
		}

		if (item == "") || strings.ContainsAny(item, " \t") || containsString(result, item) {
			continue
		}

		result = append(result, item)

		if len(result) == robotsMaxDirectives {
			break
		}
	}

	return result
}

// robotsMaxDirectives bounds how many directives are kept from one remote value
const robotsMaxDirectives = 16

// RobotsRefusesRecommendation returns TRUE when robots directives refuse what a recommendation does:
// "noindex" or "none" (do not list me), and "noai" (do not process me with AI).  "noimageai" alone refuses
// only image training, and does not refuse a recommendation.
func RobotsRefusesRecommendation(directives []string) bool {

	for _, directive := range directives {
		switch directive {
		case RobotsNoIndex, RobotsNone, RobotsNoAI:
			return true
		}
	}

	return false
}

// containsString reports whether a slice holds a value
func containsString(values []string, value string) bool {

	for _, item := range values {
		if item == value {
			return true
		}
	}

	return false
}

/******************************************
 * Actor signals
 ******************************************/

// SearchableByJSONLD returns the actor's FEP-268d default: the public when the User consents to search
// (`isIndexable`, the same setting as Mastodon's `indexable`), and otherwise the User's own actor id, the
// placeholder FEP-268d recommends for "nobody else".  It is never an empty list, which JSON-LD reads as no
// value at all.
func (user User) SearchableByJSONLD() []string {

	if user.IsIndexable {
		return []string{vocab.NamespaceActivityStreamsPublic}
	}

	return []string{user.ActivityPubURL()}
}

// RobotsDirectives returns the robots directives for this User's profile and posts
func (user User) RobotsDirectives() string {
	return RobotsDirectives(user.IsIndexable, user.AllowAITraining)
}

// ContentUsage returns the Content-Usage header value for this User's profile and posts
func (user User) ContentUsage() string {
	return ContentUsage(user.AllowAITraining)
}

// applyConsentSignals adds searchableBy, xRobotsTag, and (only when the User asked for it) SPC to the
// User's actor document, with the context that declares them.  Every value is derived from stored settings
// alone, so the fingerprint changes only when one of them does.
func (user User) applyConsentSignals(result mapof.Any) {

	result[PropertySearchableBy] = user.SearchableByJSONLD()

	if directives := user.RobotsDirectives(); directives != "" {
		result[PropertyXRobotsTag] = directives
	}

	if user.PrivacyOptOut {
		result[PropertySPC] = 1
	}

	if context, ok := result[vocab.AtContext].(sliceof.Any); ok {
		result[vocab.AtContext] = append(context, ContextConsentSignals)
	}
}

/******************************************
 * Object signals
 ******************************************/

// StreamConsentSignalsJSONLD returns the consent signals for one Stream's object document, or nil when
// none apply.  Only a User's own posts carry them (StreamIsOutboxContent), because a website page is not
// held to any one User's settings.  A nil author means the author could not be loaded, and every signal
// then fails closed: searchable by its author alone, not indexable, and no AI training.
func StreamConsentSignalsJSONLD(stream *Stream, author *User) mapof.Any {

	if !StreamIsOutboxContent(stream) {
		return nil
	}

	result := mapof.Any{}

	if searchableBy := StreamSearchableBy(stream, author); len(searchableBy) > 0 {
		result[PropertySearchableBy] = searchableBy
	}

	if author == nil {
		result[PropertyXRobotsTag] = RobotsDirectives(false, false)
		return result
	}

	// The same rule as the post's page (build.streamRobots): "noindex" whenever the post may not be
	// offered to search, whether by its author's default, its own narrower scope, or its audience
	if directives := RobotsDirectives(StreamIsSearchable(stream, author), author.AllowAITraining); directives != "" {
		result[PropertyXRobotsTag] = directives
	}

	if author.PrivacyOptOut {
		result[PropertySPC] = 1
	}

	if len(result) == 0 {
		return nil
	}

	return result
}

// DirectMessageConsentSignals returns the consent signals of a User's direct message: searchable by its
// author alone (it is never public), not indexable, no AI training unless the User allows it, and SPC
// when they asked for it.
func DirectMessageConsentSignals(user *User) mapof.Any {

	result := mapof.Any{
		PropertySearchableBy: []string{user.ActivityPubURL()},
		PropertyXRobotsTag:   RobotsDirectives(false, user.AllowAITraining),
	}

	if user.PrivacyOptOut {
		result[PropertySPC] = 1
	}

	return result
}

// ApplyConsentSignals copies a set of consent signals into a document, and declares their terms in its
// @context.  The context may be a single value or a list; it is turned into a list when needed.
func ApplyConsentSignals(document mapof.Any, signals mapof.Any) {

	if len(signals) == 0 {
		return
	}

	for key, value := range signals {
		document[key] = value
	}

	switch context := document[vocab.AtContext].(type) {

	case sliceof.Any:
		document[vocab.AtContext] = append(context, ContextConsentSignals)

	case []any:
		document[vocab.AtContext] = append(context, ContextConsentSignals)

	case nil:
		document[vocab.AtContext] = sliceof.Any{vocab.ContextTypeActivityStreams, ContextConsentSignals}

	default:
		document[vocab.AtContext] = sliceof.Any{context, ContextConsentSignals}
	}
}

// ActivityConsentSignals returns the signals of a Create or Update's object that its activity repeats:
// xRobotsTag and SPC, which say how the author's content may be used.  searchableBy stays on the object,
// because it describes who may find the object, and FEP-268d defines it there.
func ActivityConsentSignals(object mapof.Any) mapof.Any {

	result := mapof.Any{}

	for _, key := range []string{PropertyXRobotsTag, PropertySPC} {
		if value, ok := object[key]; ok {
			result[key] = value
		}
	}

	return result
}
