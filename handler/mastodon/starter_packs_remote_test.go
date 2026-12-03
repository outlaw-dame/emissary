package mastodon

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestBuildStarterPacks_Remote describes a pack another website publishes: its page, its credit, no curator,
// inferred topics, and members described from their stored profiles
func TestBuildStarterPacks_Remote(t *testing.T) {

	remotePack := model.NewRemotePack()
	remotePack.RemotePackID, _ = primitive.ObjectIDFromHex("64b0000000000000000000ff")
	remotePack.Source = model.DiscoverySourceFediDevs
	remotePack.SourceURL = "https://fedidevs.com/s/MTExNQ/"
	remotePack.Name = "WebGL & Browser Indie Game Developers"
	remotePack.Description = "Indie developers building browser games."

	actorID := "https://mastodon.gamedev.place/users/aeva"

	list := service.StarterPackList{
		Packs: []model.StarterPack{{
			Remote:         &remotePack,
			Topics:         []string{"gamedev"},
			TopicsInferred: true,
			MatchedTags:    []string{"GameDev"},
			Members:        []model.SuggestionCandidate{{ActorID: actorID}},
		}},
		Profiles: map[string]model.RemoteProfile{actorID: {ActorID: actorID, Name: "aeva", IconURL: "https://cdn.example/aeva.png"}},
	}

	packs := buildStarterPacks(starterPackTestHost, list)
	require.Len(t, packs, 1)

	encoded, err := json.Marshal(packs[0])
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(encoded, &wire))

	require.Equal(t, "64b0000000000000000000ff", wire["id"])
	require.Equal(t, "https://fedidevs.com/s/MTExNQ/", wire["url"])
	require.Equal(t, "https://fedidevs.com/s/MTExNQ/", wire["uri"])
	require.Equal(t, "fedidevs.com", wire["source"])
	require.Equal(t, map[string]any{"name": "fedidevs.com", "url": "https://fedidevs.com/s/MTExNQ/"}, wire["attribution"])
	require.NotContains(t, wire, "account", "a remote pack's curator is not known here")
	require.Equal(t, true, wire["topics_inferred"])
	require.Equal(t, "Based on your interest in #GameDev", wire["reason"])

	require.Equal(t, "aeva", packs[0].Accounts[0].DisplayName)
	require.Equal(t, "https://cdn.example/aeva.png", packs[0].Accounts[0].Avatar)
	require.Equal(t, model.EncodeRemoteAccountID(actorID), packs[0].Accounts[0].ID)

	// Derived topics are marked as such; a pack with no topic (sent only on request) names its source as the reason
	list.Packs[0].TopicsInferred = false
	list.Packs[0].TopicsDerived = true
	require.True(t, buildStarterPacks(starterPackTestHost, list)[0].TopicsDerived)

	list.Packs[0].Topics = nil
	list.Packs[0].MatchedTags = nil
	list.Packs[0].TopicsDerived = false
	require.Equal(t, "A starter pack from fedidevs.com", buildStarterPacks(starterPackTestHost, list)[0].Reason)

	// A local list carries its curator, says it is local, and names no credit
	local := buildStarterPacks(starterPackTestHost, starterPackTestList())[0]
	require.Equal(t, "local", local.Source)
	require.Nil(t, local.Attribution)
	require.NotNil(t, local.Account)
	require.False(t, local.TopicsInferred)
}
