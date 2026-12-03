package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestTopicThesaurus_IsWellFormed keeps the thesaurus data honest: every name is written as NormalizeHashtag
// returns it, no name belongs to two topics, and every related topic exists
func TestTopicThesaurus_IsWellFormed(t *testing.T) {

	owner := make(map[string]string)
	known := make(map[string]bool)

	for _, entry := range TopicThesaurus() {
		known[entry.Topic] = true
	}

	for _, entry := range TopicThesaurus() {

		names := append([]string{entry.Topic}, entry.Aliases...)
		names = append(names, entry.HashtagOnly...)

		for _, name := range names {

			normalized, ok := NormalizeHashtag(name)
			require.True(t, ok, name)
			require.Equal(t, normalized, name, "write %q as NormalizeHashtag returns it", name)

			// A topic may list its own name as hashtag-only; anything else is one topic's alone
			if previous, exists := owner[name]; exists {
				require.Equal(t, entry.Topic, previous, "%q is in two topics", name)
			}

			owner[name] = entry.Topic
		}

		for _, related := range entry.Related {
			require.True(t, known[related], "%s is related to %s, which is not a topic", entry.Topic, related)
			require.NotEqual(t, entry.Topic, related)
		}
	}
}

// TestTopicThesaurus_CoversInterests maps every onboarding hashtag to its interest's first hashtag
func TestTopicThesaurus_CoversInterests(t *testing.T) {

	for _, interest := range Interests() {
		for _, hashtag := range interest.Hashtags {
			require.Equal(t, interest.Hashtags[0], CanonicalTopic(hashtag), interest.Name)
		}
	}
}

// TestCanonicalTopic lands every spelling of a topic on the same one, and leaves an unknown hashtag as itself
func TestCanonicalTopic(t *testing.T) {

	for _, spelling := range []string{"AI", "#ai", "Artificial Intelligence", "artificial-intelligence", "#MachineLearning", "machine learning", "ML", "#GenAI", "LLMs", "DeepLearning"} {
		require.Equal(t, "ai", CanonicalTopic(spelling), spelling)
	}

	for _, spelling := range []string{"photo", "Photos", "#Fotografie", "photographers"} {
		require.Equal(t, "photography", CanonicalTopic(spelling), spelling)
	}

	require.Equal(t, "books", CanonicalTopic("#Bookstodon"))
	require.Equal(t, "climate", CanonicalTopic("ClimateChange"))
	require.Equal(t, "opensource", CanonicalTopic("FOSS"))
	require.Equal(t, "knitting", CanonicalTopic("#Knitting"), "a hashtag the thesaurus does not know is itself")
	require.Equal(t, "", CanonicalTopic("!!!"))

	// No false friends
	require.Equal(t, "mail", CanonicalTopic("mail"))
	require.Equal(t, "said", CanonicalTopic("said"))
	require.Equal(t, "start", CanonicalTopic("start"))
}

// TestTopicMatchWeight ranks the same topic over a related one, and both over none
func TestTopicMatchWeight(t *testing.T) {

	require.Equal(t, TopicMatchFull, TopicMatchWeight("ai", "AI"), "exact")
	require.Equal(t, TopicMatchFull, TopicMatchWeight("MachineLearning", "#ArtificialIntelligence"), "synonym is as good as exact")
	require.Equal(t, TopicMatchRelated, TopicMatchWeight("ai", "DataScience"), "related")
	require.Equal(t, TopicMatchRelated, TopicMatchWeight("DataScience", "ML"), "related, read both ways")
	require.Equal(t, TopicMatchNone, TopicMatchWeight("ai", "knitting"))
	require.Equal(t, TopicMatchNone, TopicMatchWeight("mail", "ml"))
	require.Equal(t, TopicMatchNone, TopicMatchWeight("said", "ai"))
	require.Equal(t, TopicMatchNone, TopicMatchWeight("", "ai"))

	require.Greater(t, TopicMatchFull, TopicMatchRelated)
	require.Greater(t, TopicMatchRelated, TopicMatchNone)
}

// TestTopicSpellings lists every name of a topic, its own first, for a query
func TestTopicSpellings(t *testing.T) {

	spellings := TopicSpellings("Machine Learning")
	require.Equal(t, "ai", spellings[0])
	require.Contains(t, spellings, "machinelearning")
	require.Contains(t, spellings, "ml")

	require.Equal(t, []string{"knitting"}, TopicSpellings("Knitting"))
	require.Empty(t, TopicSpellings("!!!"))

	require.Equal(t, []string{"datascience", "tech"}, RelatedTopics("ML"))
}
