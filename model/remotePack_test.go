package model

import (
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestInferStarterPackTopics keeps the topics at least two members feature, most featured first, at most five
func TestInferStarterPackTopics(t *testing.T) {

	topics := InferStarterPackTopics([][]string{
		{"GameDev", "WebGL", "gamedev"}, // a member's repeat counts once
		{"#gamedev", "webgl", "IndieDev"},
		{"GAMEDEV", "Rust"},
		{"rustlang"}, // a synonym counts as its topic
		{"!!!"},
	})

	require.Equal(t, []string{"gamedev", "rust", "webgl"}, topics)

	// Synonyms across members add up to one topic
	require.Equal(t, []string{"ai"}, InferStarterPackTopics([][]string{{"MachineLearning"}, {"AI"}, {"LLMs"}}))

	require.Empty(t, InferStarterPackTopics(nil))
	require.Empty(t, InferStarterPackTopics([][]string{{"solo"}}), "one member's interest says nothing about the pack")

	many := make([][]string, 0)
	for range 2 {
		many = append(many, []string{"a1", "b1", "c1", "d1", "e1", "f1", "g1"})
	}
	require.Len(t, InferStarterPackTopics(many), 5)
}

// TestStarterPack_Remote names a remote pack by its own ID and name, never an owner's
func TestStarterPack_Remote(t *testing.T) {

	remotePack := NewRemotePack()
	remotePack.Name = "Python people"

	pack := StarterPack{Remote: &remotePack}
	require.True(t, pack.IsRemote())
	require.Equal(t, remotePack.RemotePackID.Hex(), pack.ID())
	require.Equal(t, "Python people", pack.Name())
	require.Equal(t, primitive.NilObjectID, pack.OwnerID())

	require.Equal(t, "fedidevs.com", RemotePackCredit(DiscoverySourceFediDevs))
}
