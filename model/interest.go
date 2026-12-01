package model

// Interest is one of the topics a person can pick while setting up their account.  Each one follows
// one or more hashtags, with the person's consent: the first is the tag the topic is named for, and
// the rest are the spellings the fediverse actually uses for it (#bookstodon for Books, #a11y for
// Accessibility), so a new feed fills from the conversations that already exist.
type Interest struct {
	Name     string   // Label shown in onboarding, as the Qwerty design names it
	Hashtags []string // Normalized hashtags (no "#", lowercase), the primary tag first
}

// Interests returns the onboarding topics in the order the Qwerty design lists them (Onboarding
// TOPICS).  The design derived a tag by stripping a topic's name ("Anime & Manga" became
// #animemanga, which nobody uses); these are the tags people post under instead.
func Interests() []Interest {
	return []Interest{
		{"Essays", []string{"essays", "essay"}},
		{"Design", []string{"design"}},
		{"Writing", []string{"writing", "amwriting", "writingcommunity"}},
		{"Comics", []string{"comics"}},
		{"History", []string{"history"}},
		{"Politics", []string{"politics"}},
		{"Tech", []string{"tech", "technology"}},
		{"Film", []string{"film", "movies"}},
		{"Podcasts", []string{"podcasts", "podcast"}},
		{"Books", []string{"books", "bookstodon"}},
		{"Food", []string{"food", "cooking"}},
		{"Art", []string{"art", "mastoart"}},
		{"Science", []string{"science"}},
		{"Climate", []string{"climate", "climatechange"}},
		{"Gaming", []string{"gaming", "videogames"}},
		{"Photography", []string{"photography"}},
		{"Music", []string{"music"}},
		{"AI", []string{"ai"}},
		{"Sports", []string{"sports"}},
		{"Academia", []string{"academia", "academicchatter"}},
		{"Anime & Manga", []string{"anime", "manga"}},
		{"Parenting", []string{"parenting"}},
		{"Mental Health", []string{"mentalhealth"}},
		{"Pop Culture", []string{"popculture"}},
		{"Fitness", []string{"fitness"}},
		{"Global Politics", []string{"worldnews", "geopolitics"}},
		{"Accessibility", []string{"accessibility", "a11y"}},
		{"Business & Finance", []string{"business", "finance"}},
		{"Comedy", []string{"comedy", "humor"}},
		{"Entertainment", []string{"entertainment", "tv"}},
		{"Beauty & Fashion", []string{"fashion", "beauty"}},
		{"Leisure & Travel", []string{"travel"}},
		{"Animals & Wildlife", []string{"animals", "wildlife"}},
		{"Criminology", []string{"criminology", "truecrime"}},
		{"Eco-friendly", []string{"sustainability", "zerowaste"}},
	}
}

// InterestHashtags returns the hashtags for the named interests, each once, in the order given.
// Unknown names are skipped, so a client's list can never follow a tag this server did not offer.
func InterestHashtags(names ...string) []string {

	byName := make(map[string]Interest)

	for _, interest := range Interests() {
		byName[interest.Name] = interest
	}

	seen := make(map[string]bool)
	result := make([]string, 0, len(names)*2)

	for _, name := range names {
		for _, hashtag := range byName[name].Hashtags {
			if !seen[hashtag] {
				seen[hashtag] = true
				result = append(result, hashtag)
			}
		}
	}

	return result
}
