package model

import (
	"github.com/benpate/hannibal/streams"
)

// RemoteProfileLanguageCounter counts the languages an account writes in, from what RefreshRemoteProfile
// already reads: the actor's own language maps, and the activities embedded in the outbox pages it reads for
// activity.  It never loads anything: it reads raw maps only, because every hannibal getter on a bare URL
// loads it.  Each text counts each of its languages once.
type RemoteProfileLanguageCounter map[string]int

// Languages returns the languages counted, most first, at most RemoteProfileLanguagesMax, each holding at
// least remoteProfileLanguageMinShare percent of the count (TopLanguages)
func (counter RemoteProfileLanguageCounter) Languages() []string {
	return TopLanguages(counter, RemoteProfileLanguagesMax)
}

// AddActor counts the languages of the actor's name and bio (the keys of its nameMap and summaryMap, which
// asnormalizer keeps), and of its own @context's @language
func (counter RemoteProfileLanguageCounter) AddActor(actor streams.Document) {
	counter.addRaw(actor.Map(), 0)
}

// AddActivity counts the languages of one embedded outbox item: its own, and its embedded object's (a Create's
// Note), each read from contentMap, summaryMap, and nameMap keys, a `@language` in its @context, and a plain
// `language` string, as some servers write.  An item that is not an embedded object counts nothing.
func (counter RemoteProfileLanguageCounter) AddActivity(item streams.Document) {

	if !item.IsMap() {
		return
	}

	counter.addRaw(item.Map(), 0)
}

// remoteProfileLanguageMaxDepth bounds how deep embedded objects are read (an activity, then its object)
const remoteProfileLanguageMaxDepth = 1

// addRaw counts the languages one raw document names, each once, and then those of its embedded object
func (counter RemoteProfileLanguageCounter) addRaw(document map[string]any, depth int) {

	found := make(map[string]bool)

	for _, property := range []string{"contentMap", "summaryMap", "nameMap"} {
		if languageMap, isMap := document[property].(map[string]any); isMap {
			for key := range languageMap {
				if language, ok := NormalizeLanguage(key); ok {
					found[language] = true
				}
			}
		}
	}

	if language, ok := contextLanguage(document["@context"]); ok {
		found[language] = true
	}

	if value, isString := document["language"].(string); isString {
		if language, ok := NormalizeLanguage(value); ok {
			found[language] = true
		}
	}

	for language := range found {
		counter[language]++
	}

	if depth >= remoteProfileLanguageMaxDepth {
		return
	}

	if object, isMap := document["object"].(map[string]any); isMap {

		// RULE: An activity and the object it wraps are one text, so the object's languages count only when the
		// activity named none of its own
		if len(found) == 0 {
			counter.addRaw(object, depth+1)
		}
	}
}

// contextLanguage reads the default language a JSON-LD @context declares (`{"@language": "en"}`), alone or in
// a list
func contextLanguage(context any) (string, bool) {

	switch typed := context.(type) {

	case map[string]any:
		if value, isString := typed["@language"].(string); isString {
			return NormalizeLanguage(value)
		}

	case []any:
		for _, item := range typed {
			if language, ok := contextLanguage(item); ok {
				return language, true
			}
		}
	}

	return "", false
}
