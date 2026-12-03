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

// topicVocabulary maps a word, or two adjacent words written together, as NormalizeHashtag folds them, to the
// topic hashtag it names.  It holds every onboarding hashtag (Interests), each mapped to its interest's primary
// tag, so a pack about #bookstodon is about #books, plus the plain words and two-word phrases that name one of
// those topics, and a short list of software topics, because fedidevs.com's packs are mostly about software.
// It is deliberately small: a wrong topic is worse than none, so a word that commonly means something else
// ("go", "swift", "ruby", "react", "game") is not in it.
var topicVocabulary = buildTopicVocabulary()

// topicWords are the plain words and phrases that name a topic, mapped to its hashtag.  Phrases are written
// as their words run together, which is how a two-word phrase is looked up.
var topicWords = map[string]string{

	// Onboarding interests, by the words their names use
	"comic": "comics", "book": "books", "movie": "film", "movies": "film", "films": "film", "podcasting": "podcasts",
	"photographer": "photography", "photographers": "photography", "writer": "writing", "writers": "writing",
	"essayist": "essays", "essayists": "essays", "artist": "art", "artists": "art", "scientist": "science",
	"scientists": "science", "musician": "music", "musicians": "music", "historian": "history", "historians": "history",
	"videogame": "gaming", "videogames": "gaming", "gamer": "gaming", "gamers": "gaming", "designer": "design",
	"designers": "design", "animal": "animals", "academic": "academia", "academics": "academia",
	"mentalhealth": "mentalhealth", "popculture": "popculture", "climatechange": "climate", "worldnews": "worldnews",
	"truecrime": "criminology", "zerowaste": "sustainability", "parents": "parenting",

	// Software, which fedidevs.com is mostly about
	"programming": "programming", "programmer": "programming", "programmers": "programming", "developer": "programming",
	"developers": "programming", "devs": "programming", "coder": "programming", "coders": "programming", "coding": "programming",
	"python": "python", "pythonistas": "python", "javascript": "javascript", "typescript": "typescript", "rustlang": "rust",
	"golang": "golang", "kotlin": "kotlin", "php": "php", "dotnet": "dotnet", "csharp": "csharp", "java": "java",
	"django": "django", "linux": "linux", "devops": "devops", "infosec": "infosec", "cybersecurity": "infosec",
	"opensource": "opensource", "foss": "opensource", "webdev": "webdev", "webdevelopers": "webdev", "webdevelopment": "webdev",
	"gamedev": "gamedev", "gamedevs": "gamedev", "gamedevelopers": "gamedev", "gamedevelopment": "gamedev", "indiedev": "gamedev",
	"datascience": "datascience", "machinelearning": "machinelearning",
}

// buildTopicVocabulary joins the onboarding hashtags and topicWords into one lookup
func buildTopicVocabulary() map[string]string {

	result := make(map[string]string)

	for _, interest := range Interests() {

		primary := interest.Hashtags[0]

		for _, hashtag := range interest.Hashtags {
			result[hashtag] = primary
		}
	}

	for word, topic := range topicWords {
		result[word] = topic
	}

	return result
}

// DeriveTopics returns the topics a list's name and description name, as normalized hashtags without "#",
// at most DerivedTopicsMax, for a list whose author set none.  It prefers precision over recall:
//
//   - Hashtags written in the texts come first, in order, title before description, each through
//     NormalizeHashtag.
//   - Then whole words, and pairs of adjacent words run together ("open source", "mental health"), that the
//     small topicVocabulary names, in order.  Matching is by whole word only, after the folding OptOutMarkers
//     uses (HTML stripped, entities decoded, NFKC, invisible characters removed) and NormalizeHashtag's own
//     (case and accents), so "start" never matches "art".  A word the vocabulary does not hold, in any
//     language, contributes nothing.
//
// The order is deterministic: by first appearance, title first.
func DeriveTopics(texts ...string) []string {

	result := make([]string, 0, DerivedTopicsMax)

	// add keeps a value once, and never a second spelling of a topic already kept ("#bookstodon" then "books")
	add := func(value string) bool {

		known := slices.ContainsFunc(result, func(kept string) bool {
			return (kept == value) || (topicVocabulary[kept] == value) || ((topicVocabulary[value] != "") && (topicVocabulary[kept] == topicVocabulary[value]))
		})

		if (value != "") && !known {
			result = append(result, value)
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

			if value, ok := NormalizeHashtag(text[match[2]:match[3]]); ok && add(value) {
				return result
			}
		}
	}

	// 2. Words and two-word phrases the vocabulary names
	for _, text := range folded {

		words := topicWordsOf(text)

		for index := 0; index < len(words); index++ {

			// A phrase is read before its first word, and its second word is not read again on its own,
			// so "game developers" is #gamedev and not also #programming
			// Each word of a phrase has three letters at least, so two short words never run together into a
			// short topic ("a i" is never #ai)
			if (index+1 < len(words)) && (utf8.RuneCountInString(words[index]) >= 3) && (utf8.RuneCountInString(words[index+1]) >= 3) {
				if topic, ok := topicVocabulary[words[index]+words[index+1]]; ok {
					if add(topic) {
						return result
					}
					index++
					continue
				}
			}

			if topic, ok := topicVocabulary[words[index]]; ok && add(topic) {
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
