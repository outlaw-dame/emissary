package model

import (
	"time"

	"github.com/benpate/data/journal"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RemotePack is a starter pack that another website publishes: a curated, named list of fediverse accounts.
// Discovery stores it (see service/AGENTS.md, "fedidevs.com starter packs"), and starter packs offer it once
// its members' own actors have been read.  A pack only suggests accounts; it never vouches for one, so a
// member is shown only while its stored RemoteProfile may be recommended.
type RemotePack struct {
	RemotePackID  primitive.ObjectID `bson:"_id"`
	SourceURL     string             `bson:"sourceUrl"`             // The pack's own page (unique): its identity, and the link its credit names
	Source        string             `bson:"source"`                // The discovery source that read it (DiscoverySource* constant)
	Name          string             `bson:"name"`                  // The pack's name, plain text
	Description   string             `bson:"description,omitempty"` // The pack's description, plain text
	Languages     []string           `bson:"languages,omitempty"`   // The languages the pack names, when its page says
	Members       []string           `bson:"members"`               // Its members as WebFinger handles (@user@host), in the page's order
	Topics        []string           `bson:"topics"`                // Its topics, as normalized hashtags without "#", at most DerivedTopicsMax
	TopicsDerived bool               `bson:"topicsDerived"`         // TRUE when the topics were derived from its name and description (DeriveTopics), because its source sets none
	Rank          int                `bson:"rank"`                  // Its place in the source's listing, from 1
	FetchedDate   int64              `bson:"fetchedDate"`           // Unix epoch SECONDS when the pack's page was last read

	journal.Journal `json:"-" bson:",inline"`
}

// Bounds on what one RemotePack holds, and how long one is offered after its source last listed it
const (
	RemotePackMaxMembers        = 30 // Every member is queued for a read daily, so 30 packs of 30 keep a run under service's discoveryPacksMaxQueued (FEP-7aa9 allows 150)
	RemotePackMaxNameLength     = 100
	RemotePackMaxDescriptionLen = 500
	RemotePackMaxAge            = 3 * 24 * time.Hour // Discovery reads daily, so three days survives two failed runs
	RemotePackRetention         = 30 * 24 * time.Hour
)

// NewRemotePack returns a fully initialized RemotePack
func NewRemotePack() RemotePack {
	return RemotePack{
		RemotePackID: primitive.NewObjectID(),
		Languages:    make([]string, 0),
		Members:      make([]string, 0),
		Topics:       make([]string, 0),
	}
}

// RemotePackCredit names the website a source's packs come from, which every page that shows one must credit
func RemotePackCredit(source string) string {

	switch source {

	case DiscoverySourceFediDevs:
		return "fedidevs.com"
	}

	return source
}
