package model

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// TestNormalizeHashtag pins the Mastodon-compatible normalization: the same name must reach the same
// value on Mastodon and here, or a followed tag silently stops matching the posts Mastodon tags with it.
func TestNormalizeHashtag(t *testing.T) {

	valid := map[string]string{
		"apple":          "apple",
		"#Apple":         "apple",
		"  #APPLE  ":     "apple",
		"＃Apple":         "apple",          // full-width number sign
		"ＡＰＰＬＥ":          "apple",          // NFKC folds full-width letters
		"Café":           "cafe",           // Mastodon's ASCII folding table
		"Ångström":       "angstrom",       // ...
		"Łódź":           "lodz",           // ...
		"straße":         "straße",         // ß is not in Mastodon's table, and stays
		"dd1302":         "dd1302",         // trailing digits stay part of the tag
		"Mental-Health":  "mentalhealth",   // hyphens are not hashtag characters
		"mental_health":  "mental_health",  // underscores are
		"東京":             "東京",             // non-Latin scripts are kept, not transliterated
		"ｶﾀｶﾅ":           "カタカナ",           // NFKC folds half-width katakana
		"a11y":           "a11y",           // letters and digits
		"zero\u200cjoin": "zero\u200cjoin", // ZWNJ is a Mastodon separator
		"1_2":            "1_2",            // digits joined by a separator (HASHTAG_FIRST_SEQUENCE)
		"2026_01":        "2026_01",        // ...
		"1·2":            "1·2",            // ...with a middle dot
		"1・2":            "1・2",            // ...with a katakana middle dot
		"#1_2_3":         "1_2_3",          // ...
	}

	for input, expected := range valid {
		value, ok := NormalizeHashtag(input)
		require.True(t, ok, "%q should be a valid hashtag", input)
		require.Equal(t, expected, value, "normalizing %q", input)
	}

	invalid := []string{
		"",
		"#",
		"   ",
		"1234",  // digits only
		"1-2",   // the hyphen is dropped, and digits alone remain
		"_1",    // too short to be joined, and no letter
		"1_",    // ...
		"·1",    // a separator cannot start the name
		"#2026", // ...
		"---",   // nothing left
		"!!!",   // ...
		strings.Repeat("a", hashtagMaxLength+1),
	}

	for _, input := range invalid {
		_, ok := NormalizeHashtag(input)
		require.False(t, ok, "%q should not be a valid hashtag", input)
	}
}

// TestNormalizeHashtag_Idempotent requires a normalized value to normalize to itself, because the
// stored value is compared against freshly normalized post tags.
func TestNormalizeHashtag_Idempotent(t *testing.T) {

	for _, input := range []string{"Café", "ＡＰＰＬＥ", "東京", "mental_health", "Ångström"} {
		first, ok := NormalizeHashtag(input)
		require.True(t, ok)

		second, ok := NormalizeHashtag(first)
		require.True(t, ok)
		require.Equal(t, first, second)
	}
}

// TestNormalizeHashtags drops invalid names and repeats, keeping the first spelling's order.
func TestNormalizeHashtags(t *testing.T) {
	require.Equal(t,
		[]string{"apple", "cafe", "books"},
		NormalizeHashtags("#Apple", "2026", "Café", "apple", "CAFE", "books"),
	)
}

// TestInterestHashtags_AreNormalized keeps every onboarding hashtag in its normalized form, so an
// interest follows exactly the tag it names.
func TestInterestHashtags_AreNormalized(t *testing.T) {

	for _, interest := range Interests() {
		for _, hashtag := range interest.Hashtags {
			value, ok := NormalizeHashtag(hashtag)
			require.True(t, ok, interest.Name)
			require.Equal(t, hashtag, value, interest.Name)
		}
	}
}
