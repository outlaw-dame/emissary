package model

import (
	"strings"

	"github.com/benpate/data/journal"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/convert"
	"github.com/benpate/uri"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RemoteProfile is what Qwerty knows about an account on another server that it might recommend: the
// consent it publishes, the markers that refuse it, and the signals of what it is about.  There is one per
// actor in each Domain database, read from the actor's own document, never from a directory's copy of it,
// so a directory can only suggest an account and never vouch for it.
//
// Discoverable, Indexable, and CanFeature are tri-state: nil when the actor's software publishes no such flag, and then
// the account is judged by its opt-out markers alone; TRUE or FALSE when it does, and FALSE always refuses.
type RemoteProfile struct {
	RemoteProfileID primitive.ObjectID             `bson:"_id"`
	ActorID         string                         `bson:"actorId"`                   // The actor's ActivityPub ID (unique)
	Handle          string                         `bson:"handle,omitempty"`          // @username@host, when both are known
	Name            string                         `bson:"name,omitempty"`            // Display name, plain text
	IconURL         string                         `bson:"iconUrl,omitempty"`         // Avatar (the actor's icon, never its header image)
	ActorType       string                         `bson:"actorType,omitempty"`       // Person, Organization, Service, Group, Application
	AccountType     string                         `bson:"accountType,omitempty"`     // The accountType it declares, when it is another Emissary
	Discoverable    *bool                          `bson:"discoverable,omitempty"`    // toot:discoverable: consent to be featured and recommended; nil when not published
	Indexable       *bool                          `bson:"indexable,omitempty"`       // toot:indexable: consent to have its posts searched; nil when not published
	CanFeature      *bool                          `bson:"canFeature,omitempty"`      // interactionPolicy.canFeature: anyone may feature it in a Collection without asking; nil when not published
	IsBot           bool                           `bson:"isBot"`                     // An Application or Service actor
	IsLocked        bool                           `bson:"isLocked"`                  // manuallyApprovesFollowers
	IsSuspended     bool                           `bson:"isSuspended"`               // toot:suspended
	IsMemorial      bool                           `bson:"isMemorial"`                // toot:memorial
	MovedTo         string                         `bson:"movedTo,omitempty"`         // as:movedTo, when the account has moved
	OptOutMarkers   []string                       `bson:"optOutMarkers,omitempty"`   // Opt-out markers found in its bio, name, fields, tags, or featured hashtags (see OptOutMarkers)
	IsOptedOut      bool                           `bson:"isOptedOut"`                // TRUE when OptOutMarkers is not empty, stored so the database can filter on it
	IsUnavailable   bool                           `bson:"isUnavailable"`             // TRUE when its server last answered 401, 403, 404, or 410 for the actor
	UnavailableCode int                            `bson:"unavailableCode,omitempty"` // The HTTP status that made it unavailable
	FeaturedTags    []string                       `bson:"featuredTags,omitempty"`    // Its featured hashtags (Mastodon featuredTags), normalized, at most ten
	PinnedIDs       []string                       `bson:"pinnedIds,omitempty"`       // Its pinned posts (Mastodon featured), at most five
	Sources         map[string]RemoteProfileSource `bson:"sources,omitempty"`         // Where Qwerty heard of it, and why it would recommend it, keyed by RemoteProfileSourceKey so each source writes only its own entry
	FetchedDate     int64                          `bson:"fetchedDate"`               // Unix epoch SECONDS when the actor was last read
	journal.Journal `json:"-" bson:",inline"`
}

// RemoteProfileSource records one place that suggested an account, and the reason it gives
type RemoteProfileSource struct {
	Name   string `bson:"name"`           // The source: fedidb, directory:mastodon.social, owncast, ...
	Reason string `bson:"reason"`         // Why it would be recommended: popular, writer, podcaster, streamer, musician, ...
	Rank   int    `bson:"rank,omitempty"` // The source's own ordering, when it has one
	Date   int64  `bson:"date"`           // Unix epoch SECONDS when the source last listed it
}

// remoteProfileSourceKeyEscaper escapes the characters MongoDB reads inside a field name: "." separates a
// path and "$" starts an operator.  "%" is escaped first so the key can be read back unambiguously.
var remoteProfileSourceKeyEscaper = strings.NewReplacer("%", "%25", ".", "%2E", "$", "%24")

// RemoteProfileSourceKey returns the key a source is stored under in RemoteProfile.Sources.  A source name such
// as "directory:mastodon.social" holds a dot, which MongoDB would read as a path, so it is escaped; the real
// name stays in the entry's Name.
func RemoteProfileSourceKey(name string) string {
	return remoteProfileSourceKeyEscaper.Replace(name)
}

// NewRemoteProfile returns a fully initialized RemoteProfile
func NewRemoteProfile() RemoteProfile {
	return RemoteProfile{RemoteProfileID: primitive.NewObjectID(), Sources: make(map[string]RemoteProfileSource)}
}

// ID returns the RemoteProfile's primary key
func (profile RemoteProfile) ID() string {
	return profile.RemoteProfileID.Hex()
}

// IsRecommendable returns TRUE only for an account that has not refused to be found: for each of discoverable,
// indexable, and canFeature, a published flag must be TRUE (a software that publishes no such flag is not held to it); it
// carries no opt-out marker; and it is not automated, suspended, a memorial, moved, or unavailable.  Every
// recommendation passes through this, and recommendableCriteria in the service is the same rule as a query;
// change both together.  A directory listing alone is never consent.
func (profile RemoteProfile) IsRecommendable() bool {
	return !isRefused(profile.Discoverable) &&
		!isRefused(profile.Indexable) &&
		!isRefused(profile.CanFeature) &&
		!profile.IsOptedOut && (len(profile.OptOutMarkers) == 0) &&
		!profile.IsBot &&
		!profile.IsSuspended &&
		!profile.IsMemorial &&
		(profile.MovedTo == "") &&
		!profile.IsUnavailable
}

// isRefused returns TRUE for a consent flag that was published as FALSE
func isRefused(flag *bool) bool {
	return (flag != nil) && !*flag
}

// optionalBool reads a flag that may be absent: nil when the document does not carry it.  The key is looked up
// in the map itself, because hannibal reads a FALSE value as nil, which would make "said no" look like "never said".
func optionalBool(document streams.Document, name string) *bool {

	value, exists := document.Map()[name]

	if !exists || (value == nil) {
		return nil
	}

	result := convert.Bool(value)
	return &result
}

// canFeaturePublicly reads who may feature an account in a Collection (Mastodon 4.6, FEP-7aa9), from its
// interactionPolicy.canFeature: nil when the actor publishes no such policy, TRUE when its automaticApproval
// includes the public, and FALSE otherwise.  Mastodon names its followers there when the account is
// locked, and only the account itself when it is not discoverable.  An account that only accepts requests
// (manualApproval) is FALSE too, because recommending it would feature it without asking.
func canFeaturePublicly(actor streams.Document) *bool {

	policy := actor.Get("interactionPolicy").Get("canFeature")

	if !policy.IsMap() {
		return nil
	}

	result := false

	for item := range policy.Get("automaticApproval").Range() {
		switch item.ID() {
		case vocab.NamespaceActivityStreamsPublic, vocab.NamespaceASPublic, "Public":
			result = true
		}
	}

	return &result
}

// ApplyActor copies everything the actor document says about itself.  A consent flag the actor does not
// publish stays nil; see IsRecommendable for how each state is read.
func (profile *RemoteProfile) ApplyActor(actor streams.Document) {

	profile.ActorID = actor.ID()
	profile.Name = actor.Name()
	profile.IconURL = actor.Icon().URL()
	profile.ActorType = actor.Type()
	profile.Handle = ""

	if username, hostname := actor.PreferredUsername(), uri.Hostname(profile.ActorID); (username != "") && (hostname != "") {
		profile.Handle = "@" + username + "@" + hostname
	}

	// An Application or Service is automated, as Mastodon reads `bot`
	profile.IsBot = (profile.ActorType == vocab.ActorTypeApplication) || (profile.ActorType == vocab.ActorTypeService)

	// Emissary publishes its account type under the plain key, because the sanitizer strips "emissary:"
	profile.AccountType = ""
	if accountType := actor.Get("accountType"); accountType.IsString() {
		profile.AccountType = accountType.String()
	}

	profile.Discoverable = optionalBool(actor, vocab.PropertyTootDiscoverable)
	profile.Indexable = optionalBool(actor, vocab.PropertyTootIndexable)
	profile.CanFeature = canFeaturePublicly(actor)
	profile.IsLocked = actor.Get("manuallyApprovesFollowers").Bool()
	profile.IsSuspended = actor.Get("suspended").Bool()
	profile.IsMemorial = actor.Get("memorial").Bool()
	profile.MovedTo = actor.Get("movedTo").String()

	// Opt-out markers count wherever the account wrote them: bio, name, their language maps, profile
	// fields, and its own tags.  Only embedded objects are read, because every getter on a bare URL loads it.
	texts := []string{actor.Summary(), actor.Name()}
	texts = append(texts, languageMapValues(actor.Get("summaryMap"))...)
	texts = append(texts, languageMapValues(actor.Get("nameMap"))...)

	for field := range actor.Attachment().Range() {
		if field.IsMap() {
			texts = append(texts, field.Name(), field.Get("value").String())
		}
	}

	markers := make([]string, 0)

	for tag := range actor.Tag().Range() {

		if !tag.IsMap() {
			continue
		}

		texts = append(texts, tag.Name())

		if marker := OptOutMarker(tag.Name()); marker != "" {
			markers = append(markers, marker)
		}
	}

	profile.OptOutMarkers = MergeOptOutMarkers(OptOutMarkers(texts...), markers)
	profile.IsOptedOut = len(profile.OptOutMarkers) > 0
}

// languageMapValues returns every value of a language map (summaryMap, nameMap), or nothing when the value is not one
func languageMapValues(value streams.Document) []string {

	if !value.IsMap() {
		return nil
	}

	result := make([]string, 0)

	for _, item := range value.Map() {
		if text, isString := item.(string); isString {
			result = append(result, text)
		}
	}

	return result
}

// AddOptOutMarkers records more opt-out markers, such as those among its featured hashtags
func (profile *RemoteProfile) AddOptOutMarkers(markers ...string) {
	profile.OptOutMarkers = MergeOptOutMarkers(profile.OptOutMarkers, markers)
	profile.IsOptedOut = len(profile.OptOutMarkers) > 0
}

// Redact removes everything but the account's decisions from a profile that may not be recommended: what is
// kept is its id, its flags, its markers, its availability, and its sources.  Nothing that shows or describes
// the account is stored for one that refused.
func (profile *RemoteProfile) Redact() {
	profile.Name = ""
	profile.IconURL = ""
	profile.Handle = ""
	profile.FeaturedTags = nil
	profile.PinnedIDs = nil
}

// AddSource records that a source listed this account, replacing that source's earlier entry
func (profile *RemoteProfile) AddSource(source RemoteProfileSource) {

	if profile.Sources == nil {
		profile.Sources = make(map[string]RemoteProfileSource)
	}

	profile.Sources[RemoteProfileSourceKey(source.Name)] = source
}
