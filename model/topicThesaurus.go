package model

import "slices"

// TopicThesaurusVersion names the edition of the topic thesaurus.  Raise it whenever a topic, alias, or relation
// changes meaning, so a stored result computed under an older edition can be told apart (RemotePack topics are
// recomputed on every read, so nothing needs migrating today).
const TopicThesaurusVersion = 1

// ThesaurusTopic is one topic: the hashtag it is known by, every other hashtag or phrase that means the same
// thing, and the topics close to it.  Every value is written as NormalizeHashtag returns it (lowercase, no
// "#", no spaces, hyphens, or accents), which is also how "Machine Learning", "machine-learning", and
// "#MachineLearning" all arrive, so one entry covers every spelling.
type ThesaurusTopic struct {
	Topic       string   // The canonical hashtag, such as "ai"
	Aliases     []string // Hashtags and phrases that mean the same topic, matched with full weight, in text too
	HashtagOnly []string // Names that mean the topic only as a tag, the topic's own included: in running text they mean something else ("5 ml", "rust" on a bike)
	Related     []string // Broader or narrower topics, matched with a lower weight; the relation is read both ways
}

// TopicThesaurus is the curated thesaurus: data, not code.  It covers every onboarding interest (Interests,
// whose hashtags each map to their interest's first hashtag), the software topics fedidevs.com's packs are
// about, and the common fediverse spellings of each.  Precision comes first: an alias that often means
// something else is left out, or kept as HashtagOnly.  See model/AGENTS.md for how to extend it.
func TopicThesaurus() []ThesaurusTopic {
	return []ThesaurusTopic{

		// Onboarding interests
		{Topic: "essays", Aliases: []string{"essay", "essayist", "essayists", "longform", "longreads"}, Related: []string{"writing"}},
		{Topic: "design", Aliases: []string{"designer", "designers", "uxdesign", "uidesign", "graphicdesign", "productdesign"}, HashtagOnly: []string{"ux"}, Related: []string{"art"}},
		{Topic: "writing", Aliases: []string{"amwriting", "writingcommunity", "writer", "writers", "writingtips"}, Related: []string{"books", "essays"}},
		{Topic: "comics", Aliases: []string{"comic", "comicbooks", "webcomics", "webcomic", "graphicnovels", "graphicnovel"}, Related: []string{"art", "anime"}},
		{Topic: "history", Aliases: []string{"historian", "historians"}, Related: []string{"academia"}},
		{Topic: "politics", Aliases: []string{"politicalscience"}, Related: []string{"worldnews"}},
		{Topic: "tech", Aliases: []string{"technology"}, Related: []string{"programming", "ai"}},
		{Topic: "film", Aliases: []string{"movies", "movie", "films", "cinema", "filmmaking"}, Related: []string{"entertainment"}},
		{Topic: "podcasts", Aliases: []string{"podcast", "podcasting"}},
		{Topic: "books", Aliases: []string{"bookstodon", "amreading", "booklovers", "bookworm"}, HashtagOnly: []string{"reading", "book"}, Related: []string{"writing"}},
		{Topic: "food", Aliases: []string{"cooking", "recipes", "foodie", "baking"}},
		{Topic: "art", Aliases: []string{"mastoart", "artist", "artists", "artwork", "painting", "illustration"}, Related: []string{"design", "photography", "comics"}},
		{Topic: "science", Aliases: []string{"scientist", "scientists", "scicomm"}, Related: []string{"academia", "climate"}},
		{Topic: "climate", Aliases: []string{"climatechange", "climatecrisis", "climateaction"}, Related: []string{"sustainability", "science"}},
		{Topic: "gaming", Aliases: []string{"videogames", "videogame", "gamer", "gamers", "pcgaming"}, Related: []string{"gamedev"}},
		{Topic: "photography", Aliases: []string{"photographer", "photographers", "fotografie", "fotografia", "photographie", "streetphotography"}, HashtagOnly: []string{"photo", "photos"}, Related: []string{"art"}},
		{Topic: "music", Aliases: []string{"musician", "musicians"}},
		{Topic: "ai", Aliases: []string{"artificialintelligence", "machinelearning", "deeplearning", "genai", "generativeai", "llm", "llms"}, HashtagOnly: []string{"ai", "ml"}, Related: []string{"datascience", "tech"}},
		{Topic: "sports", Aliases: []string{"sport"}},
		{Topic: "academia", Aliases: []string{"academicchatter", "academics", "phdlife"}, HashtagOnly: []string{"academic"}, Related: []string{"science", "history"}},
		{Topic: "anime", Aliases: []string{"manga"}, Related: []string{"comics"}},
		{Topic: "parenting", Aliases: []string{"parenthood"}},
		{Topic: "mentalhealth", Aliases: []string{"mentalhealthawareness"}},
		{Topic: "popculture"},
		{Topic: "fitness", Aliases: []string{"workout"}},
		{Topic: "worldnews", Aliases: []string{"geopolitics", "internationalrelations"}, Related: []string{"politics"}},
		{Topic: "accessibility", Aliases: []string{"a11y"}},
		{Topic: "business", Aliases: []string{"finance"}},
		{Topic: "comedy", Aliases: []string{"humor", "humour"}},
		{Topic: "entertainment", Aliases: []string{"tv", "television"}, Related: []string{"film"}},
		{Topic: "fashion", Aliases: []string{"beauty"}},
		{Topic: "travel", Aliases: []string{"traveling", "travelling", "travelphotography"}},
		{Topic: "animals", Aliases: []string{"wildlife", "animal"}},
		{Topic: "criminology", Aliases: []string{"truecrime"}},
		{Topic: "sustainability", Aliases: []string{"zerowaste", "ecofriendly"}, Related: []string{"climate"}},

		// Software, which fedidevs.com's packs are mostly about
		{Topic: "programming", Aliases: []string{"programmer", "programmers", "developer", "developers", "devs", "coder", "coders", "coding", "softwaredevelopment", "softwareengineering"}, Related: []string{"tech", "opensource", "webdev", "gamedev", "python", "javascript", "typescript", "rust", "golang", "kotlin", "php", "dotnet", "java"}},
		{Topic: "python", Aliases: []string{"pythonistas"}, Related: []string{"django", "datascience"}},
		{Topic: "javascript", Related: []string{"typescript", "webdev"}},
		{Topic: "typescript"},
		{Topic: "rust", Aliases: []string{"rustlang"}, HashtagOnly: []string{"rust"}},
		{Topic: "golang"},
		{Topic: "kotlin"},
		{Topic: "php"},
		{Topic: "dotnet", Aliases: []string{"csharp"}},
		{Topic: "java", HashtagOnly: []string{"java"}},
		{Topic: "django"},
		{Topic: "linux", Related: []string{"opensource"}},
		{Topic: "devops"},
		{Topic: "infosec", Aliases: []string{"cybersecurity"}},
		{Topic: "opensource", Aliases: []string{"foss", "freesoftware"}},
		{Topic: "webdev", Aliases: []string{"webdevelopment", "webdevelopers", "webdeveloper"}},
		{Topic: "gamedev", Aliases: []string{"gamedevs", "gamedevelopment", "gamedevelopers", "indiedev", "indiegamedev"}, Related: []string{"gaming"}},
		{Topic: "datascience", Related: []string{"ai"}},
	}
}

// Topic match weights
const (
	TopicMatchNone    = 0 // Unrelated
	TopicMatchRelated = 1 // Broader or narrower topics (ThesaurusTopic.Related)
	TopicMatchFull    = 2 // The same topic, by its own name or a synonym
)

// topicIndex is the thesaurus as lookups
type topicIndex struct {
	canonical   map[string]string          // Every normalized name of a topic (its own, its aliases, its hashtag-only aliases) => the topic
	hashtagOnly map[string]bool            // The names that mean the topic only as a tag
	related     map[string]map[string]bool // Topic => the topics related to it, both ways
	spellings   map[string][]string        // Topic => every name it is known by, its own first
}

var topics = buildTopicIndex(TopicThesaurus())

// buildTopicIndex turns the thesaurus into lookups.  A name listed twice keeps its first topic.
func buildTopicIndex(thesaurus []ThesaurusTopic) topicIndex {

	index := topicIndex{
		canonical:   make(map[string]string),
		hashtagOnly: make(map[string]bool),
		related:     make(map[string]map[string]bool),
		spellings:   make(map[string][]string),
	}

	name := func(topic string, value string, hashtagOnly bool) {

		if _, exists := index.canonical[value]; exists {
			return
		}

		index.canonical[value] = topic
		index.spellings[topic] = append(index.spellings[topic], value)

		if hashtagOnly {
			index.hashtagOnly[value] = true
		}
	}

	relate := func(a string, b string) {

		if index.related[a] == nil {
			index.related[a] = make(map[string]bool)
		}

		index.related[a][b] = true
	}

	for _, entry := range thesaurus {

		name(entry.Topic, entry.Topic, false)

		for _, alias := range entry.Aliases {
			name(entry.Topic, alias, false)
		}

		for _, alias := range entry.HashtagOnly {
			name(entry.Topic, alias, true)
			index.hashtagOnly[alias] = true // Also when the alias is the topic's own name ("rust")
		}

		for _, other := range entry.Related {
			relate(entry.Topic, other)
			relate(other, entry.Topic)
		}
	}

	return index
}

// CanonicalTopic returns the topic a hashtag names: its thesaurus topic when it has one, and otherwise the
// hashtag itself, normalized.  It returns "" for anything NormalizeHashtag refuses.  "#MachineLearning",
// "machine learning", "ML", and "GenAI" all return "ai".
func CanonicalTopic(tag string) string {

	value, ok := NormalizeHashtag(tag)

	if !ok {
		return ""
	}

	if topic, exists := topics.canonical[value]; exists {
		return topic
	}

	return value
}

// TopicMatchWeight returns how closely two hashtags' topics match: TopicMatchFull for the same topic (by name or
// synonym), TopicMatchRelated for related topics, and TopicMatchNone otherwise
func TopicMatchWeight(a string, b string) int {

	return TopicWeight(CanonicalTopic(a), CanonicalTopic(b))
}

// TopicWeight is TopicMatchWeight for two values that are already topics (CanonicalTopic), so a caller that
// compares many pairs normalizes each value once
func TopicWeight(topicA string, topicB string) int {

	switch {

	case (topicA == "") || (topicB == ""):
		return TopicMatchNone

	case topicA == topicB:
		return TopicMatchFull

	case topics.related[topicA][topicB]:
		return TopicMatchRelated
	}

	return TopicMatchNone
}

// TopicSpellings returns every normalized name a topic is known by, its own first, so a query can find a stored
// tag in any of them.  A hashtag the thesaurus does not know returns itself, normalized.
func TopicSpellings(tag string) []string {

	topic := CanonicalTopic(tag)

	if topic == "" {
		return []string{}
	}

	if spellings, exists := topics.spellings[topic]; exists {
		return slices.Clone(spellings)
	}

	return []string{topic}
}

// RelatedTopics returns the topics related to a hashtag's topic, in a fixed order
func RelatedTopics(tag string) []string {

	result := make([]string, 0)

	for other := range topics.related[CanonicalTopic(tag)] {
		result = append(result, other)
	}

	slices.Sort(result)
	return result
}

// topicOfWord returns the topic a word or phrase names in running text, or "".  A hashtag-only alias never
// names its topic in text: "5 ml" is not about machine learning.
func topicOfWord(value string) string {

	if topics.hashtagOnly[value] {
		return ""
	}

	return topics.canonical[value]
}
