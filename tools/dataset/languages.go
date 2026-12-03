package dataset

import (
	"slices"
	"sync"

	"github.com/benpate/form"
)

// Languages returns the languages a User may choose to read (the `languages` lookup group), each by the primary
// subtag Emissary stores (model.NormalizeLanguage), labelled in English with its own name as the description.
// The eleven that Qwerty's onboarding shows as chips come first, then the rest alphabetically.  A value is
// stored on Users, so removing one orphans data; adding one is free.
func Languages() []form.LookupCode {
	return slices.Clone(languages())
}

// languages is the memoized list behind Languages.  Callers sort lookup codes in place, so Languages hands out
// a copy.
var languages = sync.OnceValue(func() []form.LookupCode {
	return []form.LookupCode{
		{Value: "en", Label: "English", Description: "English"},
		{Value: "es", Label: "Spanish", Description: "Español"},
		{Value: "fr", Label: "French", Description: "Français"},
		{Value: "de", Label: "German", Description: "Deutsch"},
		{Value: "pt", Label: "Portuguese", Description: "Português"},
		{Value: "it", Label: "Italian", Description: "Italiano"},
		{Value: "ja", Label: "Japanese", Description: "日本語"},
		{Value: "zh", Label: "Chinese", Description: "中文"},
		{Value: "cy", Label: "Welsh", Description: "Cymraeg"},
		{Value: "ar", Label: "Arabic", Description: "العربية"},
		{Value: "hi", Label: "Hindi", Description: "हिन्दी"},
		{Value: "bn", Label: "Bengali", Description: "বাংলা"},
		{Value: "ca", Label: "Catalan", Description: "Català"},
		{Value: "cs", Label: "Czech", Description: "Čeština"},
		{Value: "da", Label: "Danish", Description: "Dansk"},
		{Value: "el", Label: "Greek", Description: "Ελληνικά"},
		{Value: "eo", Label: "Esperanto", Description: "Esperanto"},
		{Value: "et", Label: "Estonian", Description: "Eesti"},
		{Value: "eu", Label: "Basque", Description: "Euskara"},
		{Value: "fa", Label: "Persian", Description: "فارسی"},
		{Value: "fi", Label: "Finnish", Description: "Suomi"},
		{Value: "ga", Label: "Irish", Description: "Gaeilge"},
		{Value: "gd", Label: "Scottish Gaelic", Description: "Gàidhlig"},
		{Value: "gl", Label: "Galician", Description: "Galego"},
		{Value: "he", Label: "Hebrew", Description: "עברית"},
		{Value: "hu", Label: "Hungarian", Description: "Magyar"},
		{Value: "id", Label: "Indonesian", Description: "Bahasa Indonesia"},
		{Value: "is", Label: "Icelandic", Description: "Íslenska"},
		{Value: "ko", Label: "Korean", Description: "한국어"},
		{Value: "lt", Label: "Lithuanian", Description: "Lietuvių"},
		{Value: "lv", Label: "Latvian", Description: "Latviešu"},
		{Value: "ms", Label: "Malay", Description: "Bahasa Melayu"},
		{Value: "nl", Label: "Dutch", Description: "Nederlands"},
		{Value: "no", Label: "Norwegian", Description: "Norsk"},
		{Value: "pl", Label: "Polish", Description: "Polski"},
		{Value: "ro", Label: "Romanian", Description: "Română"},
		{Value: "ru", Label: "Russian", Description: "Русский"},
		{Value: "sk", Label: "Slovak", Description: "Slovenčina"},
		{Value: "sl", Label: "Slovenian", Description: "Slovenščina"},
		{Value: "sr", Label: "Serbian", Description: "Српски"},
		{Value: "sv", Label: "Swedish", Description: "Svenska"},
		{Value: "sw", Label: "Swahili", Description: "Kiswahili"},
		{Value: "ta", Label: "Tamil", Description: "தமிழ்"},
		{Value: "th", Label: "Thai", Description: "ไทย"},
		{Value: "tl", Label: "Tagalog", Description: "Tagalog"},
		{Value: "tr", Label: "Turkish", Description: "Türkçe"},
		{Value: "uk", Label: "Ukrainian", Description: "Українська"},
		{Value: "ur", Label: "Urdu", Description: "اردو"},
		{Value: "vi", Label: "Vietnamese", Description: "Tiếng Việt"},
	}
})

// Regions returns the continents a User may choose (the `regions` lookup group), by the codes
// model.Regions stores, in the order Qwerty's onboarding shows them
func Regions() []form.LookupCode {
	return []form.LookupCode{
		{Value: "af", Label: "Africa"},
		{Value: "as", Label: "Asia"},
		{Value: "eu", Label: "Europe"},
		{Value: "na", Label: "North America"},
		{Value: "oc", Label: "Oceania"},
		{Value: "sa", Label: "South America"},
	}
}
