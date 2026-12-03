package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestDeriveTopics reads topics from realistic fedidevs.com pack names and descriptions: written hashtags
// first, then whole words the vocabulary names, at most three, in a fixed order
func TestDeriveTopics(t *testing.T) {

	tests := []struct {
		name        string
		title       string
		description string
		expected    []string
	}{
		{"hashtags first, in order", "Python people", "Folks who post about #Django and #DataScience.", []string{"django", "datascience", "python"}},
		{"words the vocabulary names", "WebGL & Browser Indie Game Developers", "Indie developers building free browser games, WebGL2/Three.js worlds, and web game dev tools", []string{"gamedev", "programming"}},
		{"a phrase is one topic", "Open Source maintainers", "", []string{"opensource"}},
		{"a phrase across words", "Mental health in tech", "", []string{"mentalhealth", "tech"}},
		{"a written hashtag is read as its topic", "", "#bookstodon readers and #VideoGames fans", []string{"books", "gaming"}},
		{"AI in every spelling is one topic", "Artificial Intelligence and Machine Learning", "#GenAI, ML, LLMs", []string{"ai"}},
		{"hashtag-only aliases never count as words", "5 ml of rust", "Java beans", []string{}},
		{"but they count as hashtags", "", "#ML and #Rust", []string{"ai", "rust"}},
		{"mail is not ml, and said is not ai", "Mail said", "", []string{}},
		{"ai is a word in other languages, so it counts only as a hashtag", "J'ai trouvé des musiciens", "Benvenuti ai giochi", []string{}},
		{"AI written as a hashtag still counts", "Ricercatori", "#AI e altro", []string{"ai"}},
		{"plurals that the vocabulary lists", "Photographers on Mastodon", "", []string{"photography"}},
		{"case and accents never decide", "ÉCRITURE et Photographers", "", []string{"photography"}},
		{"a language the vocabulary does not cover contributes nothing", "Entwickler aus Berlin", "Menschen, die über Softwareentwicklung schreiben", []string{}},
		{"but its hashtags still count", "Entwickler aus Berlin", "#Rust und #Linux", []string{"rust", "linux"}},
		{"at most three", "#a1 #b2 #c3 #d4", "", []string{"a1", "b2", "c3"}},
		{"art never matches inside start", "Start here", "A starter pack for smart people who restart things", []string{}},
		{"a C# is not a hashtag", "C# and F# folks", "", []string{}},
		{"a word that also means something else is left out", "Go and Swift", "", []string{}},
		{"two short words never run together", "a i", "t v", []string{}},
		{"HTML and entities are folded", "<b>&#35;Science</b> communicators", "", []string{"science"}},
	}

	for _, test := range tests {
		require.Equal(t, test.expected, DeriveTopics(test.title, test.description), test.name)
	}
}

// TestDeriveTopics_Deterministic gives the same answer every time, title before description
func TestDeriveTopics_Deterministic(t *testing.T) {

	for range 20 {
		require.Equal(t, []string{"python", "linux", "art"}, DeriveTopics("Python and Linux", "Artists too, and musicians"))
	}
}
