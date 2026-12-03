package model

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/benpate/derp"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/rosetta/schema/format"
)

// Languages are compared by their primary subtag (BCP 47, RFC 5646 section 2.2.1), lowercased: "pt-BR" and
// "pt_PT" are both "pt", and "zh-Hant" is "zh".  Region and script never separate two people's languages here,
// because recommendations only ask "can this reader read this account", and an account's posts say little more.
// See "Recommendations consider the reader's languages" in service/AGENTS.md.

// Bounds on the languages kept for one record
const (
	UserLanguagesMax          = 10 // The most languages a User may list (User.Languages)
	UserLanguagesDefaultMax   = 5  // The most languages derived from a device's Accept-Language (User.LanguagesDefault)
	RemoteProfileLanguagesMax = 3  // The most languages stored for an account another server hosts
	PackLanguagesMax          = 3  // The most languages inferred for a starter pack

	// remoteProfileLanguageMinShare is the share of an account's counted texts (in percent) that a language must
	// reach to be stored as one it posts in, so one post in another language does not label the account
	remoteProfileLanguageMinShare = 20
)

// languageNotLanguages are the codes ISO 639 reserves for "no language": undetermined, multiple, no linguistic
// content, and uncoded.  None of them says what an account can be read in, so they are never stored.
var languageNotLanguages = []string{"und", "mul", "zxx", "mis"}

// languageISO639Part2 maps the three-letter ISO 639-2 codes (bibliographic and terminology) of the languages
// most often seen to the two-letter ISO 639-1 code that BCP 47 requires in their place, so "eng" and "en" are
// one language
var languageISO639Part2 = map[string]string{
	"ara": "ar", "baq": "eu", "cat": "ca", "ces": "cs", "chi": "zh", "cym": "cy", "cze": "cs", "dan": "da",
	"deu": "de", "dut": "nl", "ell": "el", "eng": "en", "epo": "eo", "est": "et", "eus": "eu", "fas": "fa",
	"fin": "fi", "fra": "fr", "fre": "fr", "ger": "de", "gle": "ga", "glg": "gl", "gre": "el", "heb": "he",
	"hin": "hi", "hun": "hu", "ind": "id", "isl": "is", "ita": "it", "jpn": "ja", "kor": "ko", "lav": "lv",
	"lit": "lt", "may": "ms", "msa": "ms", "nld": "nl", "nob": "nb", "nno": "nn", "nor": "no", "per": "fa",
	"pol": "pl", "por": "pt", "ron": "ro", "rum": "ro", "rus": "ru", "slk": "sk", "slo": "sk", "slv": "sl",
	"spa": "es", "srp": "sr", "swe": "sv", "tha": "th", "tur": "tr", "ukr": "uk", "vie": "vi", "wel": "cy",
	"zho": "zh",
}

// NormalizeLanguage returns a language tag's primary subtag, lowercased, and FALSE for anything that is not a
// language: an empty value, a subtag that is not two or three ASCII letters (private use "x-", grandfathered
// "i-", and any typo), and ISO 639's codes for "no language".  A three-letter code that has a two-letter
// equivalent returns the two-letter code, as BCP 47 requires.
func NormalizeLanguage(value string) (string, bool) {

	value = strings.ToLower(strings.TrimSpace(value))
	value, _, _ = strings.Cut(strings.ReplaceAll(value, "_", "-"), "-")

	if (len(value) < 2) || (len(value) > 3) {
		return "", false
	}

	for _, char := range value {
		if (char < 'a') || (char > 'z') {
			return "", false
		}
	}

	if slices.Contains(languageNotLanguages, value) {
		return "", false
	}

	if twoLetter, ok := languageISO639Part2[value]; ok {
		return twoLetter, true
	}

	return value, true
}

// NormalizeLanguages returns each language once (NormalizeLanguage), in the order given, at most maxLanguages,
// dropping anything that is not one.  It never returns nil.
func NormalizeLanguages(values []string, maxLanguages int) []string {

	result := make([]string, 0, min(len(values), max(maxLanguages, 0)))

	for _, value := range values {

		if len(result) >= maxLanguages {
			break
		}

		if language, ok := NormalizeLanguage(value); ok && !slices.Contains(result, language) {
			result = append(result, language)
		}
	}

	return result
}

// MastodonLanguage returns a language as Mastodon's entities write one (a Collection's `language`, a Status's
// `language`): an ISO 639-1 two-letter code, or "" when the language has none
func MastodonLanguage(value string) string {

	if language, ok := NormalizeLanguage(value); ok && (len(language) == 2) {
		return language
	}

	return ""
}

// TopLanguages returns the languages counted most often, most first (then alphabetically), at most
// maxLanguages, keeping only those that reach remoteProfileLanguageMinShare percent of every count.  Each key
// is normalized first, and the counts of keys that normalize alike are added.
func TopLanguages(counts map[string]int, maxLanguages int) []string {

	normalized := make(map[string]int, len(counts))
	total := 0

	for key, count := range counts {

		if count <= 0 {
			continue
		}

		if language, ok := NormalizeLanguage(key); ok {
			normalized[language] += count
			total += count
		}
	}

	result := make([]string, 0, len(normalized))

	for language, count := range normalized {
		if count*100 >= total*remoteProfileLanguageMinShare {
			result = append(result, language)
		}
	}

	slices.SortFunc(result, func(a string, b string) int {
		if normalized[a] != normalized[b] {
			return normalized[b] - normalized[a]
		}
		return strings.Compare(a, b)
	})

	if len(result) > maxLanguages {
		result = result[:maxLanguages]
	}

	return result
}

// InferPackLanguages returns the languages a starter pack is in, from its members' languages: those that at
// least half of the members with a known language post in (and at least two members), most first, at most
// PackLanguagesMax.  A pack whose members' languages are unknown, or mixed, has none, and so ranks as unknown.
func InferPackLanguages(memberLanguages [][]string) []string {

	counts := make(map[string]int)
	known := 0

	for _, languages := range memberLanguages {

		languages = NormalizeLanguages(languages, RemoteProfileLanguagesMax)

		if len(languages) == 0 {
			continue
		}

		known++

		for _, language := range languages {
			counts[language]++
		}
	}

	result := make([]string, 0, len(counts))

	for language, count := range counts {
		if (count >= 2) && (count*2 >= known) {
			result = append(result, language)
		}
	}

	slices.SortFunc(result, func(a string, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})

	if len(result) > PackLanguagesMax {
		result = result[:PackLanguagesMax]
	}

	return result
}

// How a candidate's languages compare with the reader's.  Larger is better, so ranking subtracts them.
const (
	LanguageMatchOther   = -1 // Its languages are known, and the reader reads none of them
	LanguageMatchUnknown = 0  // Its languages are not known, or the reader named none: neutral
	LanguageMatchYes     = 1  // It posts in at least one language the reader reads
)

// LanguageMatchName returns the wire name of a LanguageMatch value (Emissary's extension `language_match`)
func LanguageMatchName(match int) string {

	switch {
	case match > 0:
		return "match"
	case match < 0:
		return "other"
	}

	return "unknown"
}

// LanguageFilter is the reader's languages, as recommendations rank by them.  Languages empty means the reader
// named none, and every candidate is neutral.  Strict keeps only candidates known to match, which only a
// client's explicit `languages` parameter asks for: by default a language only ranks, and never hides anyone.
type LanguageFilter struct {
	Languages []string // The reader's languages, normalized (NormalizeLanguages)
	Strict    bool     // TRUE when only candidates known to post in one of Languages may be shown
}

// NewLanguageFilter returns a ranking (not strict) filter for the provided languages
func NewLanguageFilter(languages []string) LanguageFilter {
	return LanguageFilter{Languages: NormalizeLanguages(languages, UserLanguagesMax)}
}

// IsEmpty returns TRUE when the reader named no language, so nothing is ranked or narrowed by language
func (filter LanguageFilter) IsEmpty() bool {
	return len(filter.Languages) == 0
}

// Match compares a candidate's languages with the reader's: LanguageMatchYes when they share one,
// LanguageMatchOther when the candidate's are known and share none, and LanguageMatchUnknown when either side
// names none
func (filter LanguageFilter) Match(languages []string) int {

	if filter.IsEmpty() || (len(languages) == 0) {
		return LanguageMatchUnknown
	}

	for _, language := range languages {
		if normalized, ok := NormalizeLanguage(language); ok && slices.Contains(filter.Languages, normalized) {
			return LanguageMatchYes
		}
	}

	return LanguageMatchOther
}

// Allows returns TRUE when a candidate with this LanguageMatch may be shown: always, unless the filter is
// strict, and then only a known match
func (filter LanguageFilter) Allows(match int) bool {
	return !filter.Strict || filter.IsEmpty() || (match == LanguageMatchYes)
}

/******************************************
 * Schema format
 ******************************************/

// SchemaFormatLanguage is the schema format of a field that holds one language (User.Languages' items).  It
// stores the primary subtag (NormalizeLanguage), accepts an empty value, and refuses anything that is not a
// language, so a form shows the problem.
const SchemaFormatLanguage = "language"

// init registers SchemaFormatLanguage with rosetta, which accepts a format only before its first schema lookup
func init() {
	schema.UseFormat(SchemaFormatLanguage, languageFormat)
}

// languageFormat is the rosetta format behind SchemaFormatLanguage
func languageFormat(_ string) format.StringFormat {

	return func(value string) (string, error) {

		if strings.TrimSpace(value) == "" {
			return "", nil
		}

		language, ok := NormalizeLanguage(value)

		if !ok {
			return "", derp.Validation("Must be a language code, such as en or pt-BR.")
		}

		return language, nil
	}
}

// Where a reader's languages came from, in order of precedence (User.LanguagePreference)
const (
	LanguageSourceChosen  = "chosen"  // The User chose them (User.Languages)
	LanguageSourceDefault = "default" // Derived once from their device and stored (User.LanguagesDefault)
	LanguageSourceLocale  = "locale"  // Their account's Locale
	LanguageSourceRequest = "request" // This request's Accept-Language, because nothing is stored
	LanguageSourceNone    = "none"    // Nothing says, so nothing is ranked by language
)

// LanguagePreference returns the languages this User reads, and where they came from: their own choice
// (Languages), else the default derived from their device and stored once (LanguagesDefault), else the
// primary subtag of their Locale, else this request's Accept-Language header (pass "" when there is no
// request), else none.  The first that names a language wins; they are never merged.
func (user *User) LanguagePreference(acceptLanguage string) ([]string, string) {

	if languages := NormalizeLanguages(user.Languages, UserLanguagesMax); len(languages) > 0 {
		return languages, LanguageSourceChosen
	}

	if languages := NormalizeLanguages(user.LanguagesDefault, UserLanguagesDefaultMax); len(languages) > 0 {
		return languages, LanguageSourceDefault
	}

	if languages := NormalizeLanguages([]string{user.Locale}, 1); len(languages) > 0 {
		return languages, LanguageSourceLocale
	}

	if languages := ParseAcceptLanguage(acceptLanguage, UserLanguagesDefaultMax); len(languages) > 0 {
		return languages, LanguageSourceRequest
	}

	return []string{}, LanguageSourceNone
}

// PreferredLanguages returns the languages this User reads from what is stored (LanguagePreference with no
// request): what ranks their recommendations, and what describes a publication's list when it names none
func (user *User) PreferredLanguages() []string {
	languages, _ := user.LanguagePreference("")
	return languages
}

// RecommendsLanguageCode returns the language of this publication's Recommends list as its owner set it,
// normalized, or "" when the owner set none (or something that is not a language)
func (user *User) RecommendsLanguageCode() string {

	if language, ok := NormalizeLanguage(user.RecommendsLanguage); ok {
		return language
	}

	return ""
}

// RecommendsLanguages returns the languages a Recommends list is offered in as a starter pack: the language
// its owner set for it, or else the languages its owner reads
func (user *User) RecommendsLanguages() []string {

	if language := user.RecommendsLanguageCode(); language != "" {
		return []string{language}
	}

	return user.PreferredLanguages()
}

// NormalizeLanguageFields keeps the User's languages and regions in their stored form: each language as its
// primary subtag, each once, within its bound, and only the continents Regions lists.  The schema checks each
// value; this removes repeats and blanks, which a schema cannot.
func (user *User) NormalizeLanguageFields() {
	user.Languages = NormalizeLanguages(user.Languages, UserLanguagesMax)
	user.LanguagesDefault = NormalizeLanguages(user.LanguagesDefault, UserLanguagesDefaultMax)
	user.Regions = NormalizeRegions(user.Regions)
	user.RecommendsLanguage = user.RecommendsLanguageCode()
}

/******************************************
 * Accept-Language
 ******************************************/

// Bounds on how much of an Accept-Language header is read
const (
	acceptLanguageMaxLength = 512
	acceptLanguageMaxRanges = 20
)

// ParseAcceptLanguage returns the languages an Accept-Language header (RFC 9110 section 12.5.4) asks for,
// best first: each range's primary subtag (NormalizeLanguage), ordered by its quality value (a missing q is
// 1, and the header's own order breaks ties), each once, at most maxLanguages.  "*", a range with q=0, and
// anything malformed are skipped.  Only the first acceptLanguageMaxLength bytes and acceptLanguageMaxRanges
// ranges are read, so a long header costs nothing more.
func ParseAcceptLanguage(header string, maxLanguages int) []string {

	// RULE: A cut header drops its last, partial range, so "kok" cut to "ko" never names another language
	if len(header) > acceptLanguageMaxLength {
		header = header[:acceptLanguageMaxLength]

		if last := strings.LastIndex(header, ","); last >= 0 {
			header = header[:last]
		}
	}

	type weighted struct {
		language string
		quality  float64
	}

	ranges := make([]weighted, 0, 4)

	for index, part := range strings.Split(header, ",") {

		if index >= acceptLanguageMaxRanges {
			break
		}

		tag, parameters, _ := strings.Cut(part, ";")
		quality := 1.0

		if name, value, found := strings.Cut(strings.TrimSpace(parameters), "="); found && strings.EqualFold(strings.TrimSpace(name), "q") {

			parsed, err := strconv.ParseFloat(strings.TrimSpace(value), 64)

			// RULE: A quality is a number from 0 to 1; NaN compares false with both bounds, so it is refused by name
			if (err != nil) || math.IsNaN(parsed) || (parsed < 0) || (parsed > 1) {
				continue
			}

			quality = parsed
		}

		if quality <= 0 {
			continue
		}

		if language, ok := NormalizeLanguage(tag); ok {
			ranges = append(ranges, weighted{language: language, quality: quality})
		}
	}

	slices.SortStableFunc(ranges, func(a weighted, b weighted) int {
		switch {
		case a.quality > b.quality:
			return -1
		case a.quality < b.quality:
			return 1
		}
		return 0
	})

	languages := make([]string, 0, len(ranges))

	for _, item := range ranges {
		languages = append(languages, item.language)
	}

	return NormalizeLanguages(languages, maxLanguages)
}

/******************************************
 * Regions
 ******************************************/

// RegionsMax is the most continents a User may choose
const RegionsMax = 6

// The continents a User may choose in onboarding, by the two-letter continent codes GeoNames uses
const (
	RegionAfrica       = "af"
	RegionAsia         = "as"
	RegionEurope       = "eu"
	RegionNorthAmerica = "na"
	RegionOceania      = "oc"
	RegionSouthAmerica = "sa"
)

// Regions returns every continent a User may choose, in the order onboarding shows them
func Regions() []string {
	return []string{RegionAfrica, RegionAsia, RegionEurope, RegionNorthAmerica, RegionOceania, RegionSouthAmerica}
}

// NormalizeRegions returns each known continent once (lowercased), in the order given, never nil
func NormalizeRegions(values []string) []string {

	result := make([]string, 0, min(len(values), RegionsMax))

	for _, value := range values {

		value = strings.ToLower(strings.TrimSpace(value))

		if slices.Contains(Regions(), value) && !slices.Contains(result, value) && (len(result) < RegionsMax) {
			result = append(result, value)
		}
	}

	return result
}
