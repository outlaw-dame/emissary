package model

import (
	"strings"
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

// TestOptOutMarkers_PlainWords counts every marker written as a plain word, without "#", as a whole word
// in any case (Damon, 2026-12-01)
func TestOptOutMarkers_PlainWords(t *testing.T) {

	for _, marker := range []string{"NoAI", "NoBot", "NoIndex", "NoCrawl", "NoCrawling", "NoSearch", "NoLLM", "NoLLMs"} {
		require.NotEmpty(t, OptOutMarkers("Writer. "+marker+" please."), marker)
		require.NotEmpty(t, OptOutMarkers(strings.ToUpper(marker)), marker+" upper case")
	}

	cases := map[string][]string{
		"noai":                        {"noai"},
		"Policy: noai, nobot.":        {"noai", "nobot"},
		"pianoai":                     nil, // inside a word
		"noaiart":                     nil,
		"nobotany":                    nil,
		"snobot":                      nil,
		"no ai":                       nil, // two words are not the marker
		"no_ai":                       nil,
		"<p>NoLLMs</p>":               {"nollms"},
		"email: me#noai@example.test": nil,
	}

	for text, expected := range cases {
		require.Equal(t, normalizeEmpty(expected), OptOutMarkers(text), text)
	}
}

// TestOptOutMarkers_Entities decodes HTML entities after stripping tags, so an encoded "#" still counts
func TestOptOutMarkers_Entities(t *testing.T) {

	for _, text := range []string{"&#35;NoAI", "&#x23;NoAI", "&num;NoAI", "Hi &#35;<span>NoAI</span>", "&#78;oAI"} {
		require.Equal(t, []string{"noai"}, OptOutMarkers(text), text)
	}
}

// TestOptOutMarkers_FormatCharacters removes invisible format characters (Unicode Cf) that would split a marker
func TestOptOutMarkers_FormatCharacters(t *testing.T) {

	for _, text := range []string{
		"#No\u00adAI",      // soft hyphen
		"#No\u200bAI",      // zero-width space
		"#No\u200dBot",     // zero-width joiner
		"#\u200cNoIndex",   // zero-width non-joiner
		"\ufeffNoSearch",   // byte-order mark
		"#No&shy;Crawl",    // soft hyphen as an entity
		"#NoLLM\u2060s",    // word joiner
		"\u202eNoAI\u202c", // bidi override
	} {
		require.NotEmpty(t, OptOutMarkers(text), text)
	}
}

// TestOptOutMarker reads a tag's name with or without its "#"
func TestOptOutMarker(t *testing.T) {
	require.Equal(t, "noai", OptOutMarker("#NoAI"))
	require.Equal(t, "noai", OptOutMarker("NoAI"))
	require.Equal(t, "nobot", OptOutMarker("＃ＮｏＢｏｔ"))
	require.Equal(t, "noindex", OptOutMarker("No\u200bIndex"))
	require.Empty(t, OptOutMarker("#NoAIArt"))
	require.Empty(t, OptOutMarker("books"))
	require.True(t, IsOptOutMarker("nollms"))
	require.False(t, IsOptOutMarker(""))
}

func normalizeEmpty(value []string) []string {
	if value == nil {
		return []string{}
	}
	return value
}
