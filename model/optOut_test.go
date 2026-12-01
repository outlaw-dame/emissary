package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestOptOutMarkers finds every marker Damon named, in any case, and only as a standalone hashtag
func TestOptOutMarkers(t *testing.T) {

	// Every required marker, in the case written in the requirement
	for _, marker := range []string{"#NoAI", "#NoBot", "#NoIndex", "#NoCrawl", "#NoCrawling", "#NoSearch", "#NoLLM", "#NoLLMs"} {
		require.NotEmpty(t, OptOutMarkers("Writer. "+marker+" please."), marker)
		require.NotEmpty(t, OptOutMarkers(marker), marker+" alone")
	}

	cases := map[string][]string{
		"plain bio":                   nil,
		"I write about #AI and #bots": nil,
		"#NoAIArt is my project":      nil, // a longer tag is not the marker
		"email: me#noai@example.test": nil, // inside a word
		"#NOAI":                       {"noai"},
		"#noai, #NoBot.":              {"noai", "nobot"},
		"(#nollms)":                   {"nollms"},
		"<p>Hi <a href=\"/tags/noindex\">#<span>noindex</span></a></p>": {"noindex"},
		"＃ＮｏＡＩ":          {"noai"}, // full-width letters fold under NFKC
		"#nobots #nobot": {"nobot", "nobots"},
	}

	for text, expected := range cases {
		require.Equal(t, normalizeEmpty(expected), OptOutMarkers(text), text)
	}

	// Any of several texts counts: bio, display name, profile fields
	require.Equal(t, []string{"nocrawl"}, OptOutMarkers("A bio", "Name", "Website", "#NoCrawl"))
}

func normalizeEmpty(value []string) []string {
	if value == nil {
		return []string{}
	}
	return value
}
