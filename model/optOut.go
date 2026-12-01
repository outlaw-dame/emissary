package model

import (
	stdhtml "html"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/benpate/rosetta/html"
	"golang.org/x/text/unicode/norm"
)

// optOutMarkers are the words an account uses to refuse being crawled, indexed, bridged, or fed to AI.
// Qwerty never recommends an account that carries one, written as a hashtag (#NoAI) or as a plain word
// (NoAI).  No standard defines them: Bridgy Fed honours #nobot and #nobridge, directory services such as
// Holos and Start Directory honour #nobot, #noindex, #nosearch, and #noarchive, and the rest are the
// conventions people use against AI and crawling.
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

// optOutPattern finds an opt-out marker, with or without its "#".  Whether it stands alone as a whole word
// ("#NoAI" and "NoAI", not "#NoAIArt", "a#noai", or "pianoai") is checked around each match by isTagBoundary,
// because Go's regexp has no lookaround, and a pattern that consumed the space after one marker would miss
// "#nobots #nobot".  The longer spellings come first so "#nobots" is not read as "#nobot" followed by an "s".
// A leading "#" is part of the match, so "a#noai" is refused by the letter before the "#" and is never
// retried as the bare word "noai".
var optOutPattern = regexp.MustCompile(`#?(` + strings.Join(longestFirst(optOutMarkers), "|") + `)`)

// OptOutMarkers returns every opt-out marker found in the provided texts (a bio, a display name, profile
// field names and values, their language maps), each once, in the order of optOutMarkers.  An empty result
// means the account has not opted out by marker.  See normalizeOptOutText for what is folded first.
func OptOutMarkers(texts ...string) []string {

	found := make(map[string]bool)

	for _, text := range texts {

		text = normalizeOptOutText(text)

		for _, match := range optOutPattern.FindAllStringSubmatchIndex(text, -1) {

			before, _ := utf8.DecodeLastRuneInString(text[:match[0]])
			after, _ := utf8.DecodeRuneInString(text[match[1]:])

			if isTagBoundary(before) && isTagBoundary(after) {
				found[text[match[2]:match[3]]] = true
			}
		}
	}

	return orderedMarkers(found)
}

// normalizeOptOutText folds every spelling of a marker into the one the pattern reads.  HTML tags are stripped,
// so a marker inside a link to the hashtag still counts; entities are decoded after that, so "&#35;NoAI",
// "&#x23;NoAI", and "&num;NoAI" read as "#NoAI"; NFKC folds compatibility characters (full-width "＃ＮｏＡＩ");
// and Unicode format characters (category Cf: soft hyphens, zero-width spaces and joiners, bidi marks) are
// removed, because they are invisible and would otherwise split a marker that every reader sees whole.
func normalizeOptOutText(text string) string {

	text = html.ToText(text)
	text = stdhtml.UnescapeString(text)
	text = norm.NFKC.String(text)
	text = strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, text)

	return strings.ToLower(text)
}

// orderedMarkers returns the markers present in the set, in the order of optOutMarkers
func orderedMarkers(found map[string]bool) []string {

	result := make([]string, 0, len(found))

	for _, marker := range optOutMarkers {
		if found[marker] {
			result = append(result, marker)
		}
	}

	return result
}

// MergeOptOutMarkers returns the union of two marker lists, each once, in the order of optOutMarkers
func MergeOptOutMarkers(first []string, second []string) []string {

	found := make(map[string]bool, len(first)+len(second))

	for _, marker := range first {
		found[marker] = true
	}

	for _, marker := range second {
		found[marker] = true
	}

	return orderedMarkers(found)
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

// OptOutMarker returns the opt-out marker that a tag's name is, or an empty string.  The name may be written
// with or without its "#", in any case, and is folded as OptOutMarkers folds text.
func OptOutMarker(name string) string {

	name = strings.TrimSpace(normalizeOptOutText(name))
	name = strings.TrimPrefix(name, "#")

	if slices.Contains(optOutMarkers, name) {
		return name
	}

	return ""
}

// IsOptOutMarker returns TRUE for a tag name that is an opt-out marker, with or without its "#"
func IsOptOutMarker(name string) bool {
	return OptOutMarker(name) != ""
}
