package mastodon

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestStarterPack_ThesaurusOnTheWire names the User's own spelling, the topic it matched through, and a related
// match apart, in Emissary's own fields
func TestStarterPack_ThesaurusOnTheWire(t *testing.T) {

	list := starterPackTestList()
	list.Packs[0].Topics = []string{"ai"}
	list.Packs[0].MatchedTags = []string{"MachineLearning"}

	pack := buildStarterPacks(starterPackTestHost, list)[0]
	require.Equal(t, []string{"MachineLearning"}, pack.MatchedTags)
	require.Equal(t, []string{"ai"}, pack.MatchedTopics)
	require.Equal(t, "Based on your interest in #MachineLearning", pack.Reason)

	list.Packs[0].MatchedTags = nil
	list.Packs[0].RelatedTags = []string{"DataScience"}

	pack = buildStarterPacks(starterPackTestHost, list)[0]
	require.Equal(t, "Related to your interest in #DataScience", pack.Reason)

	encoded, err := json.Marshal(pack)
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(encoded, &wire))
	require.Equal(t, []any{"DataScience"}, wire["related_tags"])
	require.NotContains(t, wire, "matched_topics", "no empty list")
}

// TestSuggestionExtension_RelatedInterests sends a related-only interest apart, with its own reason, and never
// a value Mastodon does not define
func TestSuggestionExtension_RelatedInterests(t *testing.T) {

	candidate := model.SuggestionCandidate{ActorID: "https://remote.example/users/a", Sources: []string{}}
	candidate.AddRelatedInterest("DataScience")

	extension := suggestionExtensionFor(candidate, map[primitive.ObjectID]object.Account{})
	require.NotNil(t, extension)
	require.Empty(t, extension.Interests)
	require.Equal(t, []string{"DataScience"}, extension.RelatedInterests)
	require.Equal(t, "Related to your interest in #DataScience", extension.Reason)

	candidate.AddInterest("MachineLearning")
	extension = suggestionExtensionFor(candidate, map[primitive.ObjectID]object.Account{})
	require.Equal(t, []string{"MachineLearning"}, extension.Interests)
	require.Equal(t, []string{"ai"}, extension.Topics)
	require.Equal(t, "Based on your interest in #MachineLearning", extension.Reason)

	// Without the opt-in, nothing of it is sent
	stripped := suggestionsForClient([]model.SuggestionCandidate{candidate}, false)
	require.Empty(t, stripped, "an interest-only candidate reaches only a client that asks")
}

// TestCompareSuggestionCandidates_RelatedAfterFull ranks a full interest match over a related one
func TestCompareSuggestionCandidates_RelatedAfterFull(t *testing.T) {

	full := model.SuggestionCandidate{Interests: []string{"ai"}, Order: 2}
	related := model.SuggestionCandidate{RelatedInterests: []string{"ai", "tech"}, Order: 1}
	none := model.SuggestionCandidate{Order: 0}

	require.Negative(t, model.CompareSuggestionCandidates(full, related))
	require.Negative(t, model.CompareSuggestionCandidates(related, none))
}
