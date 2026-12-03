package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestSuggestionInterests_Thesaurus matches a followed hashtag to a featured one through the topic thesaurus:
// the same topic by any spelling at full weight, a related topic apart, and no false friends
func TestSuggestionInterests_Thesaurus(t *testing.T) {

	interests := newSuggestionInterests([]model.TagFollow{
		{Name: "MachineLearning", Value: "machinelearning"}, // newest
		{Name: "Photography", Value: "photography"},
		{Name: "knitting", Value: "knitting"},
	})

	full, related := interests.matchWeighted([]string{"AI"})
	require.Equal(t, []string{"MachineLearning"}, full, "a synonym matches in full, named in the User's spelling")
	require.Empty(t, related)

	full, related = interests.matchWeighted([]string{"#GenAI", "Fotografie"})
	require.Equal(t, []string{"MachineLearning", "Photography"}, full, "in the User's follow order")
	require.Empty(t, related)

	full, related = interests.matchWeighted([]string{"DataScience"})
	require.Empty(t, full)
	require.Equal(t, []string{"MachineLearning"}, related, "a related topic matches apart, at a lower weight")

	full, related = interests.matchWeighted([]string{"datascience", "ml"})
	require.Equal(t, []string{"MachineLearning"}, full)
	require.Empty(t, related, "a full match is never also related")

	full, related = interests.matchWeighted([]string{"mail", "said", "start"})
	require.Empty(t, full)
	require.Empty(t, related)

	require.Equal(t, []string{"knitting"}, interests.match([]string{"#Knitting"}), "a hashtag the thesaurus does not know matches exactly")

	// The query asks for every spelling of the topic, and of the related topics
	spellings := interests.spellings()
	require.Contains(t, spellings, "ai")
	require.Contains(t, spellings, "artificialintelligence")
	require.Contains(t, spellings, "fotografie")
	require.Contains(t, spellings, "datascience")
	require.Contains(t, spellings, "knitting")
	require.LessOrEqual(t, len(spellings), suggestionMaxInterestSpellings)
}

// TestCompareStarterPacks_RelatedAfterFull ranks a full match over a related one, whatever the members
func TestCompareStarterPacks_RelatedAfterFull(t *testing.T) {

	full := model.StarterPack{Owner: starterPackTestOwner(), MatchedTags: []string{"ai"}}
	related := model.StarterPack{Owner: starterPackTestOwner(), RelatedTags: []string{"ai"}, Members: make([]model.SuggestionCandidate, 50)}
	none := model.StarterPack{Owner: starterPackTestOwner(), Members: make([]model.SuggestionCandidate, 90)}

	ranked := rankStarterPacks([]model.StarterPack{none, related, full}, 10)
	require.Equal(t, []string{"ai"}, ranked[0].MatchedTags)
	require.Equal(t, []string{"ai"}, ranked[1].RelatedTags)
	require.Empty(t, ranked[2].RelatedTags)
}
