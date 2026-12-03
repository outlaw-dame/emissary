package model

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DerivedTopicsMax is the most topics DeriveTopics returns for one text
const DerivedTopicsMax = 3

// derivedHashtagPattern finds a hashtag written in a text.  A match counts only when the character before its
// "#" cannot be part of a word (isTagBoundary), so "C#" and "a#b" are not hashtags.
var derivedHashtagPattern = regexp.MustCompile(`#([\p{L}\p{N}_]+)`)

// DeriveTopics returns the topics a list's name and description name, as canonical topics (CanonicalTopic),
// at most DerivedTopicsMax, for a list whose author set none.  It prefers precision over recall:
//
//   - Hashtags written in the texts come first, in order, title before description, each as its topic
//     ("#MachineLearning" is #ai; a hashtag the thesaurus does not know is kept, normalized).
//   - Then whole words, and pairs of adjacent words of three letters or more run together ("open source",
//     "artificial intelligence"), that the topic thesaurus names in running text (TopicThesaurus; a
//     hashtag-only alias such as "ml" or "rust" never counts as a plain word).  Matching is by whole word only,
//     after the folding OptOutMarkers uses (HTML stripped, entities decoded, NFKC, invisible characters removed)
//     and NormalizeHashtag's own (case and accents), so "start" never matches "art" and "mail" never matches
//     "ml".  A word the thesaurus does not hold, in any language, contributes nothing.
//
// The order is deterministic: by first appearance, title first.
func DeriveTopics(texts ...string) []string {

	result := make([]string, 0, DerivedTopicsMax)

	add := func(topic string) bool {

		if (topic != "") && !slices.Contains(result, topic) {
			result = append(result, topic)
		}

		return len(result) >= DerivedTopicsMax
	}

	folded := make([]string, 0, len(texts))

	for _, text := range texts {
		folded = append(folded, normalizeOptOutText(text))
	}

	// 1. Hashtags the author wrote
	for _, text := range folded {

		for _, match := range derivedHashtagPattern.FindAllStringSubmatchIndex(text, -1) {

			before, _ := utf8.DecodeLastRuneInString(text[:match[0]])

			if !isTagBoundary(before) {
				continue
			}

			if add(CanonicalTopic(text[match[2]:match[3]])) {
				return result
			}
		}
	}

	// 2. Words and two-word phrases the thesaurus names
	for _, text := range folded {

		words := topicWordsOf(text)

		for index := 0; index < len(words); index++ {

			// A phrase is read before its first word, and its second word is not read again on its own,
			// so "game developers" is #gamedev and not also #programming.  Each word of a phrase has three
			// letters at least, so two short words never run together into a short topic ("a i" is never #ai).
			if (index+1 < len(words)) && (utf8.RuneCountInString(words[index]) >= 3) && (utf8.RuneCountInString(words[index+1]) >= 3) {
				if topic := topicOfWord(words[index] + words[index+1]); topic != "" {
					if add(topic) {
						return result
					}
					index++
					continue
				}
			}

			if add(topicOfWord(words[index])) {
				return result
			}
		}
	}

	return result
}

// topicWordsOf splits a folded text into words, each through NormalizeHashtag, dropping anything that is not
// a word.  A hashtag's "#" separates like any other punctuation, so "#Python" also reads as the word "python".
func topicWordsOf(text string) []string {

	fields := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && (r != '_')
	})

	result := make([]string, 0, len(fields))

	for _, field := range fields {
		if value, ok := NormalizeHashtag(field); ok {
			result = append(result, value)
		}
	}

	return result
}
