package model

import (
	"github.com/benpate/data/journal"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RemoteProfile is what Qwerty knows about an account on another server that it might recommend: the
// consent it publishes, the markers that refuse it, and the signals of what it is about.  There is one per
// actor in each Domain database, read from the actor's own document, never from a directory's copy of it,
// so a directory can only suggest an account and never vouch for it.
type RemoteProfile struct {
	RemoteProfileID primitive.ObjectID             `bson:"_id"`
	ActorID         string                         `bson:"actorId"`                 // The actor's ActivityPub ID (unique)
	Handle          string                         `bson:"handle,omitempty"`        // @username@host, when known
	Name            string                         `bson:"name,omitempty"`          // Display name, plain text
	IconURL         string                         `bson:"iconUrl,omitempty"`       // Avatar
	ActorType       string                         `bson:"actorType,omitempty"`     // Person, Organization, Service, Group, Application
	AccountType     string                         `bson:"accountType,omitempty"`   // The emissary:accountType it declares, when it is another Emissary
	Discoverable    bool                           `bson:"discoverable"`            // toot:discoverable: consent to be featured and recommended
	Indexable       bool                           `bson:"indexable"`               // toot:indexable: consent to have its posts searched
	IsBot           bool                           `bson:"isBot"`                   // An Application or Service actor
	IsLocked        bool                           `bson:"isLocked"`                // manuallyApprovesFollowers
	IsSuspended     bool                           `bson:"isSuspended"`             // toot:suspended
	IsMemorial      bool                           `bson:"isMemorial"`              // toot:memorial
	MovedTo         string                         `bson:"movedTo,omitempty"`       // as:movedTo, when the account has moved
	OptOutMarkers   []string                       `bson:"optOutMarkers,omitempty"` // Opt-out markers found in its bio, name, fields, or tags (see OptOutMarkers)
	IsOptedOut      bool                           `bson:"isOptedOut"`              // TRUE when OptOutMarkers is not empty, stored so the database can filter on it
	FeaturedTags    []string                       `bson:"featuredTags,omitempty"`  // Its featured hashtags (Mastodon featuredTags), normalized, at most ten
	PinnedIDs       []string                       `bson:"pinnedIds,omitempty"`     // Its pinned posts (Mastodon featured), at most five
	Sources         map[string]RemoteProfileSource `bson:"sources,omitempty"`       // Where Qwerty heard of it, and why it would recommend it, keyed by source name so each source writes only its own entry
	FetchedDate     int64                          `bson:"fetchedDate"`             // Unix epoch SECONDS when the actor was last read
	journal.Journal `json:"-" bson:",inline"`
}

// RemoteProfileSource records one place that suggested an account, and the reason it gives
type RemoteProfileSource struct {
	Name   string `bson:"name"`           // The source: fedidb, directory:mastodon.social, owncast, ...
	Reason string `bson:"reason"`         // Why it would be recommended: popular, writer, podcaster, streamer, musician, ...
	Rank   int    `bson:"rank,omitempty"` // The source's own ordering, when it has one
	Date   int64  `bson:"date"`           // Unix epoch SECONDS when the source last listed it
}

// NewRemoteProfile returns a fully initialized RemoteProfile
func NewRemoteProfile() RemoteProfile {
	return RemoteProfile{RemoteProfileID: primitive.NewObjectID(), Sources: make(map[string]RemoteProfileSource)}
}

// ID returns the RemoteProfile's primary key
func (profile RemoteProfile) ID() string {
	return profile.RemoteProfileID.Hex()
}

// IsRecommendable returns TRUE only for an account that has asked to be found and has not refused it: it
// is discoverable AND indexable, carries no opt-out marker, is not automated, suspended, a memorial, or
// moved.  Every recommendation passes through this; a directory listing alone is never consent.
func (profile RemoteProfile) IsRecommendable() bool {
	return profile.Discoverable &&
		profile.Indexable &&
		!profile.IsOptedOut && (len(profile.OptOutMarkers) == 0) &&
		!profile.IsBot &&
		!profile.IsSuspended &&
		!profile.IsMemorial &&
		(profile.MovedTo == "")
}

// ApplyActor copies everything the actor document says about itself.  Absent flags read as FALSE, as
// Mastodon and FEP-5feb read them: an account that never said it may be found has not consented.
func (profile *RemoteProfile) ApplyActor(actor streams.Document) {

	profile.ActorID = actor.ID()
	profile.Name = actor.Name()
	profile.IconURL = actor.IconOrImage().URL()
	profile.ActorType = actor.Type()
	profile.Handle = actor.UsernameOrID()

	// An Application or Service is automated, as Mastodon reads `bot`
	profile.IsBot = (profile.ActorType == vocab.ActorTypeApplication) || (profile.ActorType == vocab.ActorTypeService)
	profile.AccountType = actor.Get("emissary:accountType").String()

	profile.Discoverable = actor.Get(vocab.PropertyTootDiscoverable).Bool()
	profile.Indexable = actor.Get(vocab.PropertyTootIndexable).Bool()
	profile.IsLocked = actor.Get("manuallyApprovesFollowers").Bool()
	profile.IsSuspended = actor.Get("suspended").Bool()
	profile.IsMemorial = actor.Get("memorial").Bool()
	profile.MovedTo = actor.Get("movedTo").String()

	// Opt-out markers count wherever the account wrote them: bio, name, profile fields, and its own tags
	texts := []string{actor.Summary(), actor.Name()}

	for field := range actor.Attachment().Range() {
		texts = append(texts, field.Name(), field.Get("value").String())
	}

	for tag := range actor.Tag().Range() {
		texts = append(texts, tag.Name())
	}

	profile.OptOutMarkers = OptOutMarkers(texts...)
	profile.IsOptedOut = len(profile.OptOutMarkers) > 0
}

// AddSource records that a source listed this account, replacing that source's earlier entry
func (profile *RemoteProfile) AddSource(source RemoteProfileSource) {

	if profile.Sources == nil {
		profile.Sources = make(map[string]RemoteProfileSource)
	}

	profile.Sources[source.Name] = source
}
