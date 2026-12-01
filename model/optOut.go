package model

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/benpate/rosetta/html"
	"golang.org/x/text/unicode/norm"
)

// optOutMarkers are the words an account uses to refuse being crawled, indexed, bridged, or fed to AI.
// Qwerty never recommends an account that carries one.  No standard defines them: Bridgy Fed honours
// #nobot and #nobridge, directory services such as Holos and Start Directory honour #nobot, #noindex,
// #nosearch, and #noarchive, and the rest are the conventions people use against AI and crawling.
var optOutMarkers = []string{
	"noai",
	"nobot", "nobots",
	"noindex",
	"nocrawl", "nocrawling",
	"nosearch",
	"nollm", "nollms",
	"noarchive",
	"nobridge",
	"norobot", "norobots",
}

// optOutPattern finds a hashtag that starts with an opt-out marker.  Whether it stands alone ("#NoAI", not
// "#NoAIArt" or "a#noai") is checked around each match by isTagBoundary, because Go's regexp has no
// lookaround, and a pattern that consumed the space after one marker would miss "#nobots #nobot".
// The longer spellings come first so "#nobots" is not read as "#nobot" followed by an "s".
var optOutPattern = regexp.MustCompile(`#(` + strings.Join(longestFirst(optOutMarkers), "|") + `)`)

// OptOutMarkers returns every opt-out marker found in the provided texts (a bio, a display name, profile
// field names and values), each once, in the order of optOutMarkers.  HTML is stripped first, so a marker
// inside a link to the hashtag still counts.  An empty result means the account has not opted out by marker.
func OptOutMarkers(texts ...string) []string {

	found := make(map[string]bool)

	for _, text := range texts {

		text = html.ToText(text)
		text = strings.ToLower(norm.NFKC.String(text))

		for _, match := range optOutPattern.FindAllStringSubmatchIndex(text, -1) {

			before, _ := utf8.DecodeLastRuneInString(text[:match[0]])
			after, _ := utf8.DecodeRuneInString(text[match[1]:])

			if isTagBoundary(before) && isTagBoundary(after) {
				found[text[match[2]:match[3]]] = true
			}
		}
	}

	result := make([]string, 0, len(found))

	for _, marker := range optOutMarkers {
		if found[marker] {
			result = append(result, marker)
		}
	}

	return result
}

// isTagBoundary returns TRUE for a rune that cannot be part of a hashtag (utf8.RuneError marks either end of
// the text, as DecodeRune reports there)
func isTagBoundary(r rune) bool {
	return (r == utf8.RuneError) || (!unicode.IsLetter(r) && !unicode.IsNumber(r) && (r != '_'))
}

// longestFirst returns the values sorted longest first, so an alternation prefers the longer of two
// spellings that share a prefix
func longestFirst(values []string) []string {
	result := slices.Clone(values)
	slices.SortStableFunc(result, func(a, b string) int { return len(b) - len(a) })
	return result
}

// IsOptOutMarker returns TRUE for a normalized hashtag that is an opt-out marker
func IsOptOutMarker(hashtag string) bool {
	return slices.Contains(optOutMarkers, strings.ToLower(strings.TrimPrefix(hashtag, "#")))
}
