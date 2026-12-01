package model

import (
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// hashtagMaxLength is the longest normalized hashtag that can be followed, in characters
const hashtagMaxLength = 100

// hashtagSeparators are the joiners that Mastodon keeps inside a hashtag (Tag::HASHTAG_SEPARATORS)
const hashtagSeparators = "_·・\u200c"

// hashtagFoldFrom and hashtagFoldTo are Mastodon's ASCIIFolding table (app/lib/ascii_folding.rb),
// character for character, so a followed tag matches the same posts it would on Mastodon
const hashtagFoldFrom = "ÀÁÂÃÄÅàáâãäåĀāĂăĄąÇçĆćĈĉĊċČčÐðĎďĐđÈÉÊËèéêëĒēĔĕĖėĘęĚěĜĝĞğĠġĢģĤĥĦħÌÍÎÏìíîïĨĩĪīĬĭĮįİıĴĵĶķĸĹĺĻļĽľĿŀŁłÑñŃńŅņŇňŉŊŋÒÓÔÕÖØòóôõöøŌōŎŏŐőŔŕŖŗŘřŚśŜŝŞşŠšſŢţŤťŦŧÙÚÛÜùúûüŨũŪūŬŭŮůŰűŲųŴŵÝýÿŶŷŸŹźŻżŽž"
const hashtagFoldTo = "AAAAAAaaaaaaAaAaAaCcCcCcCcCcDdDdDdEEEEeeeeEeEeEeEeEeGgGgGgGgHhHhIIIIiiiiIiIiIiIiIiJjKkkLlLlLlLlLlNnNnNnNnnNnOOOOOOooooooOoOoOoRrRrRrSsSsSsSssTtTtTtUUUUuuuuUuUuUuUuUuUuWwYyyYyYZzZzZz"

// hashtagFolding maps each folded character to its ASCII equivalent
var hashtagFolding = func() map[rune]rune {

	from := []rune(hashtagFoldFrom)
	to := []rune(hashtagFoldTo)
	result := make(map[rune]rune, len(from))

	for index, char := range from {
		result[char] = to[index]
	}

	return result
}()

// NormalizeHashtag returns the value that identifies a hashtag for following and matching, and
// FALSE when the name cannot be a hashtag.  It follows Mastodon's HashtagNormalizer step for step:
// NFKC (which also folds full-width CJK), lowercase, Mastodon's ASCII folding table, then every
// character dropped that is not a letter, a digit, a Thai tone mark, or one of Mastodon's joiners.
// A leading "#" is ignored.  What remains must match Mastodon's HASHTAG_NAME_RE (matchesHashtagName):
// a letter somewhere, or digits joined by a separator ("1_2"); digits alone, or nothing left, are
// refused, and so is a name longer than hashtagMaxLength.
//
// This is deliberately NOT model.ToToken, which keeps hyphens and serves SearchTags, and NOT
// buzzrelay's normalization (deunicode, lowercase, strip whitespace and "-"), which transliterates
// every script; the relay actor's canonical id comes from a GET instead (see RelaySubscription).
func NormalizeHashtag(name string) (string, bool) {

	name = strings.TrimSpace(name)
	name = strings.TrimLeft(name, "#＃")
	name = norm.NFKC.String(name)
	name = strings.ToLower(name)

	result := make([]rune, 0, len(name))

	for _, char := range name {

		if folded, ok := hashtagFolding[char]; ok {
			char = folded
		}

		if !isHashtagCharacter(char) {
			continue
		}

		result = append(result, char)
	}

	if (len(result) > hashtagMaxLength) || !matchesHashtagName(result) {
		return "", false
	}

	return string(result), true
}

// matchesHashtagName mirrors Mastodon's HASHTAG_NAME_RE (app/models/tag.rb), anchored at both ends:
//
//	HASHTAG_LAST_SEQUENCE:  [[:word:]_]*[[:alpha:]][[:word:]_]*
//	HASHTAG_FIRST_SEQUENCE: [[:word:]_][[:word:]SEP]*[[:alpha:]SEP][[:word:]SEP]*[[:word:]_]
//
// So a name is either word characters with at least one letter, or at least three word characters
// and separators that start and end with a word character and hold a letter or a separator in
// between, which is what admits "1_2" and "1·2" while refusing "1234".
func matchesHashtagName(name []rune) bool {

	if len(name) == 0 {
		return false
	}

	// HASHTAG_LAST_SEQUENCE
	allWord := true
	hasAlpha := false

	for _, char := range name {

		if !isHashtagWord(char) {
			allWord = false
		}

		if isHashtagAlpha(char) {
			hasAlpha = true
		}
	}

	if allWord && hasAlpha {
		return true
	}

	// HASHTAG_FIRST_SEQUENCE
	last := len(name) - 1

	if (len(name) < 3) || !isHashtagWord(name[0]) || !isHashtagWord(name[last]) {
		return false
	}

	hasJoint := false

	for index, char := range name {

		isSeparator := strings.ContainsRune(hashtagSeparators, char)

		if !isHashtagWord(char) && !isSeparator {
			return false
		}

		if (index > 0) && (index < last) && (isHashtagAlpha(char) || isSeparator) {
			hasJoint = true
		}
	}

	return hasJoint
}

// isHashtagWord mirrors Onigmo's Unicode [[:word:]] (UTS #18 \w): Alphabetic, marks, decimal
// digits, connector punctuation (which includes "_"), and the joiners ZWNJ and ZWJ
func isHashtagWord(char rune) bool {
	return isHashtagAlpha(char) ||
		unicode.Is(unicode.M, char) ||
		unicode.Is(unicode.Nd, char) ||
		unicode.Is(unicode.Pc, char) ||
		(char == '\u200c') || (char == '\u200d')
}

// isHashtagAlpha mirrors Onigmo's Unicode [[:alpha:]], the Alphabetic property: letters, letter
// numbers, and Other_Alphabetic
func isHashtagAlpha(char rune) bool {
	return unicode.IsLetter(char) || unicode.Is(unicode.Nl, char) || unicode.Is(unicode.Other_Alphabetic, char)
}

// NormalizeHashtags normalizes every name, dropping the invalid ones and the repeats, in order
func NormalizeHashtags(names ...string) []string {

	seen := make(map[string]bool, len(names))
	result := make([]string, 0, len(names))

	for _, name := range names {

		value, ok := NormalizeHashtag(name)

		if !ok || seen[value] {
			continue
		}

		seen[value] = true
		result = append(result, value)
	}

	return result
}

// isHashtagCharacter mirrors Mastodon's HASHTAG_INVALID_CHARS_RE, which keeps [[:alnum:]] (Unicode
// Alphabetic plus decimal digits), U+0E47..U+0E4E, and the separators
func isHashtagCharacter(char rune) bool {

	if unicode.IsLetter(char) || unicode.Is(unicode.Nd, char) || unicode.Is(unicode.Nl, char) {
		return true
	}

	if unicode.Is(unicode.Other_Alphabetic, char) {
		return true
	}

	if char >= '็' && char <= '๎' {
		return true
	}

	return strings.ContainsRune(hashtagSeparators, char)
}
