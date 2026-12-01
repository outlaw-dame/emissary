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
// A leading "#" is ignored.  A name with no letter (digits only, or nothing left) is refused, as
// Mastodon's HASHTAG_NAME_RE refuses it, and so is one longer than hashtagMaxLength.
//
// This is deliberately NOT model.ToToken, which keeps hyphens and serves SearchTags, and NOT
// buzzrelay's normalization (deunicode, lowercase, strip whitespace and "-"), which transliterates
// every script; the relay actor's canonical id comes from a GET instead (see RelaySubscription).
func NormalizeHashtag(name string) (string, bool) {

	name = strings.TrimSpace(name)
	name = strings.TrimLeft(name, "#＃")
	name = norm.NFKC.String(name)
	name = strings.ToLower(name)

	var result strings.Builder
	hasLetter := false
	length := 0

	for _, char := range name {

		if folded, ok := hashtagFolding[char]; ok {
			char = folded
		}

		if !isHashtagCharacter(char) {
			continue
		}

		if unicode.IsLetter(char) {
			hasLetter = true
		}

		result.WriteRune(char)
		length++
	}

	if !hasLetter || length > hashtagMaxLength {
		return "", false
	}

	return result.String(), true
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
