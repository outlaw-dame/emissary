package model

import (
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
)

// PropertyCanFeature is the part of an actor's interactionPolicy that says who may feature it in a
// Collection (Mastodon 4.6, FEP-7aa9)
const PropertyCanFeature = "canFeature"

// ContextCanFeature declares canFeature exactly as Mastodon does (app/helpers/context_helper.rb,
// interaction_policies): under FEP-7aa9's own namespace, not GoToSocial's.  interactionPolicy and
// automaticApproval come from vocab.ContextTypeGoToSocial, which Mastodon also uses for them.
var ContextCanFeature = map[string]any{
	PropertyCanFeature: map[string]any{"@id": "https://w3id.org/fep/7aa9#canFeature", "@type": "@id"},
}

// InteractionPolicyJSONLD returns the User's interactionPolicy as Mastodon's ActorSerializer writes it:
// canFeature's automaticApproval names the public when the User is discoverable, and otherwise only the
// User themself.  It is never an empty list, which a JSON-LD reader would read as no policy at all.
// Emissary has no locked (manually approved) accounts, so Mastodon's third case, the followers
// collection, never applies.  model.RemoteProfile's canFeaturePublicly is the reading side; the two must
// round-trip (TestUser_CanFeature_RoundTrips).
func (user User) InteractionPolicyJSONLD() mapof.Any {

	automaticApproval := []string{user.ActivityPubURL()}

	if user.IsDiscoverable {
		automaticApproval = []string{vocab.NamespaceActivityStreamsPublic}
	}

	return mapof.Any{
		PropertyCanFeature: mapof.Any{
			vocab.PropertyAutomaticApproval: automaticApproval,
		},
	}
}
