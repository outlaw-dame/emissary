package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestHashtagFormat stores one hashtag as typed, without "#", and refuses any value whose raw spelling is not a
// hashtag, even when NormalizeHashtag would accept what is left after dropping the rest
func TestHashtagFormat(t *testing.T) {

	valid := map[string]string{
		"":                   "",
		"#":                  "",
		"  ":                 "",
		"poetry":             "poetry",
		"#Poetry":            "Poetry",
		" ＃MachineLearning ": "MachineLearning",
		"Écriture":           "Écriture",
		"open_source":        "open_source",
		"日本語":                "日本語",
	}

	for input, expected := range valid {
		value, err := hashtagFormat("")(input)
		require.NoError(t, err, input)
		require.Equal(t, expected, value, input)
	}

	for _, input := range []string{
		"two words",
		"poetry#",
		"#a#b",
		"1234",
		"poetry!",
		"<b>poetry</b>",
		`"><script>alert(1)</script>`,
		"poetry-books",
		"po.etry",
		"https://example.com/tags/poetry",
	} {
		_, err := hashtagFormat("")(input)
		require.Error(t, err, input)
	}
}

// TestRecommendsTopicName_RefusesARawSpellingThatIsNotAHashtag never publishes a stored value that the format
// would refuse, such as one written before the format existed
func TestRecommendsTopicName_RefusesARawSpellingThatIsNotAHashtag(t *testing.T) {

	user := NewUser()

	user.RecommendsTopic = "#Poetry"
	require.Equal(t, "Poetry", user.RecommendsTopicName())

	user.RecommendsTopic = "<b>poetry</b>"
	require.Equal(t, "", user.RecommendsTopicName())
}
