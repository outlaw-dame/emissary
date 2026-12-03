package model

import (
	"strings"
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
)

func TestNormalizeLanguage(t *testing.T) {

	accepted := map[string]string{
		"en":         "en",
		" EN ":       "en",
		"pt-BR":      "pt",
		"pt_PT":      "pt",
		"zh-Hant-TW": "zh",
		"eng":        "en", // ISO 639-2 has a two-letter equivalent
		"ger":        "de", // bibliographic spelling too
		"yue":        "yue",
		"fil":        "fil",
	}

	for value, expected := range accepted {
		language, ok := NormalizeLanguage(value)
		require.True(t, ok, value)
		require.Equal(t, expected, language, value)
	}

	for _, value := range []string{"", "e", "english", "x-klingon", "i-default", "und", "mul", "zxx", "mis", "e1", "日本", "*"} {
		_, ok := NormalizeLanguage(value)
		require.False(t, ok, value)
	}
}

func TestNormalizeLanguages(t *testing.T) {
	require.Equal(t, []string{"pt", "en"}, NormalizeLanguages([]string{"pt-BR", "", "und", "EN", "pt-PT", "en-GB"}, 10))
	require.Equal(t, []string{"pt"}, NormalizeLanguages([]string{"pt", "en"}, 1))
	require.NotNil(t, NormalizeLanguages(nil, 5))
	require.Empty(t, NormalizeLanguages([]string{"en"}, 0))
}

func TestMastodonLanguage(t *testing.T) {
	require.Equal(t, "pt", MastodonLanguage("pt-BR"))
	require.Equal(t, "", MastodonLanguage("yue"), "no ISO 639-1 code, so Mastodon's two-letter field stays empty")
	require.Equal(t, "", MastodonLanguage("und"))
}

func TestParseAcceptLanguage(t *testing.T) {

	// Quality values order the list; the header's own order breaks ties
	require.Equal(t, []string{"pt", "en", "fr"}, ParseAcceptLanguage("en;q=0.8, pt-BR, fr;q=0.5, pt;q=0.9", 5))
	require.Equal(t, []string{"de", "en"}, ParseAcceptLanguage("de-DE,de;q=0.9,en-US;q=0.8,en;q=0.7", 5))

	// "*", q=0, and malformed ranges are skipped
	require.Equal(t, []string{"cy"}, ParseAcceptLanguage("*, en;q=0, cy, xx-;q=abc, fr;q=2", 5))

	// At most maxLanguages
	require.Equal(t, []string{"en", "fr"}, ParseAcceptLanguage("en, fr, de, it", 2))

	require.Empty(t, ParseAcceptLanguage("", 5))

	// A quality that is not a number from 0 to 1 is refused, NaN and infinities included
	require.Equal(t, []string{"cy"}, ParseAcceptLanguage("en;q=NaN, fr;q=inf, de;q=-Inf, cy", 5))

	// A header cut at its bound drops its last, partial range: "kok" cut to "ko" would name Korean
	header := "en," + strings.Repeat(" ", acceptLanguageMaxLength-5) + "kok"
	require.Equal(t, []string{"en"}, ParseAcceptLanguage(header, 5))
}

// FuzzParseAcceptLanguage never panics, and never returns more than it was asked for or anything not normalized
func FuzzParseAcceptLanguage(f *testing.F) {

	f.Add("en-US,en;q=0.9,fr;q=0.8")
	f.Add("*;q=0.1, x-klingon, i-enochian;q=NaN")
	f.Add(strings.Repeat("en;q=0.5,", 200))

	f.Fuzz(func(t *testing.T, header string) {

		languages := ParseAcceptLanguage(header, UserLanguagesDefaultMax)
		require.LessOrEqual(t, len(languages), UserLanguagesDefaultMax)

		for _, language := range languages {
			normalized, ok := NormalizeLanguage(language)
			require.True(t, ok)
			require.Equal(t, normalized, language)
		}
	})
}

func TestTopLanguages(t *testing.T) {

	// One post in German among many in English is not a language the account writes in
	require.Equal(t, []string{"en"}, TopLanguages(map[string]int{"en": 18, "de": 1, "en-GB": 2}, 3))

	// Two languages each well used, most first, then alphabetically
	require.Equal(t, []string{"pt", "en"}, TopLanguages(map[string]int{"en": 5, "pt": 8}, 3))
	require.Equal(t, []string{"cy", "en"}, TopLanguages(map[string]int{"en": 5, "cy": 5}, 3))

	// At most maxLanguages; nothing for nothing
	require.Equal(t, []string{"cy"}, TopLanguages(map[string]int{"en": 5, "cy": 5}, 1))
	require.Empty(t, TopLanguages(map[string]int{"und": 9}, 3))
}

func TestInferPackLanguages(t *testing.T) {

	// Most members write in Portuguese; one in English does not make the pack English
	require.Equal(t, []string{"pt"}, InferPackLanguages([][]string{{"pt"}, {"pt", "en"}, {"pt"}, {"de"}, nil}))

	// Mixed packs, and packs whose members' languages are unknown, have none
	require.Empty(t, InferPackLanguages([][]string{{"pt"}, {"en"}, {"de"}, {"fr"}}))
	require.Empty(t, InferPackLanguages([][]string{nil, nil}))

	// One member is never enough
	require.Empty(t, InferPackLanguages([][]string{{"pt"}}))
}

func TestLanguageFilter(t *testing.T) {

	reader := NewLanguageFilter([]string{"pt-BR", "en"})
	require.Equal(t, []string{"pt", "en"}, reader.Languages)

	require.Equal(t, LanguageMatchYes, reader.Match([]string{"de", "EN-gb"}))
	require.Equal(t, LanguageMatchOther, reader.Match([]string{"de"}))
	require.Equal(t, LanguageMatchUnknown, reader.Match(nil), "an account whose language is unknown is neutral")
	require.Equal(t, LanguageMatchUnknown, LanguageFilter{}.Match([]string{"de"}), "a reader who named none ranks nothing")

	// Ranking never hides anyone; only a strict filter does, and only what is not known to match
	for _, match := range []int{LanguageMatchYes, LanguageMatchUnknown, LanguageMatchOther} {
		require.True(t, reader.Allows(match))
	}

	strict := LanguageFilter{Languages: []string{"pt"}, Strict: true}
	require.True(t, strict.Allows(LanguageMatchYes))
	require.False(t, strict.Allows(LanguageMatchUnknown))
	require.False(t, strict.Allows(LanguageMatchOther))

	require.Equal(t, "match", LanguageMatchName(LanguageMatchYes))
	require.Equal(t, "other", LanguageMatchName(LanguageMatchOther))
	require.Equal(t, "unknown", LanguageMatchName(LanguageMatchUnknown))
}

// TestUser_LanguagePreference pins the order of precedence: the User's choice, then the stored default, then
// Locale, then the request's Accept-Language, then none, never merged
func TestUser_LanguagePreference(t *testing.T) {

	user := NewUser()

	languages, source := user.LanguagePreference("")
	require.Empty(t, languages)
	require.Equal(t, LanguageSourceNone, source)

	languages, source = user.LanguagePreference("cy, en;q=0.5")
	require.Equal(t, []string{"cy", "en"}, languages)
	require.Equal(t, LanguageSourceRequest, source)

	user.Locale = "pt-BR"
	languages, source = user.LanguagePreference("cy")
	require.Equal(t, []string{"pt"}, languages)
	require.Equal(t, LanguageSourceLocale, source)

	user.LanguagesDefault = sliceof.String{"de", "en"}
	languages, source = user.LanguagePreference("cy")
	require.Equal(t, []string{"de", "en"}, languages)
	require.Equal(t, LanguageSourceDefault, source)

	user.Languages = sliceof.String{"ar"}
	languages, source = user.LanguagePreference("cy")
	require.Equal(t, []string{"ar"}, languages)
	require.Equal(t, LanguageSourceChosen, source)
	require.Equal(t, []string{"ar"}, user.PreferredLanguages())
}

func TestUser_RecommendsLanguages(t *testing.T) {

	user := NewUser()
	user.Languages = sliceof.String{"en", "pt"}
	require.Equal(t, []string{"en", "pt"}, user.RecommendsLanguages(), "the owner's languages when the list names none")

	user.RecommendsLanguage = "cy-GB"
	require.Equal(t, "cy", user.RecommendsLanguageCode())
	require.Equal(t, []string{"cy"}, user.RecommendsLanguages(), "the list's own language wins")
}

func TestUser_NormalizeLanguageFields(t *testing.T) {

	user := NewUser()
	user.Languages = sliceof.String{"pt-BR", "pt", "", "EN"}
	user.Regions = sliceof.String{"EU", "eu", "atlantis", "sa"}
	user.RecommendsLanguage = "not a language"
	user.NormalizeLanguageFields()

	require.Equal(t, sliceof.String{"pt", "en"}, user.Languages)
	require.Equal(t, sliceof.String{"eu", "sa"}, user.Regions)
	require.Equal(t, "", user.RecommendsLanguage)
}

// TestUserSchema_Languages checks the schema stores a language as its primary subtag and refuses a non-language
func TestUserSchema_Languages(t *testing.T) {

	s := schema.New(UserSchema())
	user := NewUser()

	require.NoError(t, s.Set(&user, "languages.0", "pt-BR"))
	require.NoError(t, s.Set(&user, "languages.1", "cy"))
	require.Equal(t, sliceof.String{"pt", "cy"}, user.Languages)

	require.NoError(t, s.Set(&user, "recommendsLanguage", "ar-EG"))
	require.Equal(t, "ar", user.RecommendsLanguage)

	require.Error(t, s.Set(&user, "recommendsLanguage", "klingon!"))
	require.Error(t, s.Set(&user, "regions.0", "mars"))
}

func TestRegions(t *testing.T) {
	require.Len(t, Regions(), RegionsMax)
	require.Equal(t, []string{"oc", "af"}, NormalizeRegions([]string{" OC", "af", "an", "oc"}))
	require.NotNil(t, NormalizeRegions(nil))
}

// TestRemoteProfileLanguageCounter reads languages only from what is embedded, never loading a link
func TestRemoteProfileLanguageCounter(t *testing.T) {

	counter := RemoteProfileLanguageCounter{}

	// The actor's own language maps
	counter.AddActor(streams.NewDocument(map[string]any{
		"id":         "https://remote.example/users/ana",
		"summaryMap": map[string]any{"pt-BR": "Olá", "en": "Hello"},
		"nameMap":    map[string]any{"pt": "Ana"},
	}))

	// A Mastodon post: the language is the object's contentMap key, counted once however many maps name it
	counter.AddActivity(streams.NewDocument(map[string]any{
		"type":   "Create",
		"object": map[string]any{"type": "Note", "contentMap": map[string]any{"pt": "Bom dia"}, "summaryMap": map[string]any{"pt": "CW"}},
	}))

	// A post whose language is its @context's @language
	counter.AddActivity(streams.NewDocument(map[string]any{
		"type":     "Create",
		"@context": []any{"https://www.w3.org/ns/activitystreams", map[string]any{"@language": "pt-PT"}},
		"object":   map[string]any{"type": "Note", "content": "Boa tarde"},
	}))

	// A bare link names nothing, and is never loaded
	counter.AddActivity(streams.NewDocument("https://remote.example/statuses/1"))

	// "und" is not a language
	counter.AddActivity(streams.NewDocument(map[string]any{"type": "Create", "object": map[string]any{"contentMap": map[string]any{"und": "?"}}}))

	require.Equal(t, 3, counter["pt"])
	require.Equal(t, 1, counter["en"])
	require.Equal(t, []string{"pt", "en"}, counter.Languages())

	// An account that may not be recommended keeps nothing that describes it, its languages included
	profile := NewRemoteProfile()
	profile.Languages = counter.Languages()
	profile.Redact()
	require.Nil(t, profile.Languages)
}

// TestCompareSuggestionCandidates_Languages boosts a known match, demotes a known other language, and leaves an
// unknown language neutral, after topic and before activity, friends, and popularity
func TestCompareSuggestionCandidates_Languages(t *testing.T) {

	match := SuggestionCandidate{ActorID: "match", LanguageMatch: LanguageMatchYes, Order: 3}
	unknown := SuggestionCandidate{ActorID: "unknown", LanguageMatch: LanguageMatchUnknown, Order: 2}
	other := SuggestionCandidate{ActorID: "other", LanguageMatch: LanguageMatchOther, Order: 1, FriendCount: 9}

	require.Negative(t, CompareSuggestionCandidates(match, unknown), "a match ranks before an unknown language")
	require.Negative(t, CompareSuggestionCandidates(unknown, other), "an unknown language ranks before a known other one, friends or not")
	require.Negative(t, CompareSuggestionCandidates(match, other))

	// Two unknowns keep the order they had without languages
	require.Negative(t, CompareSuggestionCandidates(SuggestionCandidate{Order: 1}, SuggestionCandidate{Order: 2}))

	// Topic comes first: more matched interests beat a language match
	interested := SuggestionCandidate{Interests: []string{"Writing", "Poetry"}, LanguageMatch: LanguageMatchOther}
	require.Negative(t, CompareSuggestionCandidates(interested, SuggestionCandidate{Interests: []string{"Writing"}, LanguageMatch: LanguageMatchYes}))

	// Hand-picked accounts are never reordered by language
	picked := SuggestionCandidate{Sources: []string{SuggestionSourceFeatured}, LanguageMatch: LanguageMatchOther}
	require.Negative(t, CompareSuggestionCandidates(picked, match))
}

// TestCompareStarterPacks_Languages ranks packs by the reader's languages among packs as relevant by topic
func TestCompareStarterPacks_Languages(t *testing.T) {

	pack := func(name string, matched int, members int, language int) StarterPack {
		owner := NewUser()
		owner.RecommendsName = name
		return StarterPack{Owner: owner, MatchedTags: make([]string, matched), Members: make([]SuggestionCandidate, members), LanguageMatch: language}
	}

	require.Negative(t, CompareStarterPacks(pack("z", 1, 2, LanguageMatchYes), pack("a", 1, 30, LanguageMatchUnknown)), "a match beats more members")
	require.Negative(t, CompareStarterPacks(pack("z", 1, 2, LanguageMatchUnknown), pack("a", 1, 30, LanguageMatchOther)), "unknown is neutral, ahead of a known other language")
	require.Negative(t, CompareStarterPacks(pack("z", 2, 1, LanguageMatchOther), pack("a", 1, 30, LanguageMatchYes)), "topic first")
	require.Negative(t, CompareStarterPacks(pack("a", 1, 5, LanguageMatchUnknown), pack("b", 1, 5, LanguageMatchUnknown)), "unchanged without languages")
}
