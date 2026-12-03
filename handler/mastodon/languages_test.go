package mastodon

import (
	"bytes"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRequestedLanguages(t *testing.T) {
	require.Equal(t, []string{"pt", "en"}, requestedLanguages(url.Values{"languages": {"pt-BR,en", "pt"}}))
	require.Equal(t, []string{"cy", "ar"}, requestedLanguages(url.Values{"languages[]": {"cy", "ar", "und"}}))
	require.Empty(t, requestedLanguages(url.Values{}))
	require.Empty(t, requestedLanguages(url.Values{"languages": {"klingon!"}}))
}

// TestHasInvalidLanguages refuses a strict filter that names no language, rather than answering unfiltered,
// and treats an empty parameter as not sent
func TestHasInvalidLanguages(t *testing.T) {
	require.True(t, hasInvalidLanguages(url.Values{"languages": {"klingon!"}}))
	require.True(t, hasInvalidLanguages(url.Values{"languages[]": {"und", "x-klingon"}}))
	require.False(t, hasInvalidLanguages(url.Values{"languages": {"klingon!", "pt"}}), "one language is enough")
	require.False(t, hasInvalidLanguages(url.Values{"languages": {""}}))
	require.False(t, hasInvalidLanguages(url.Values{"languages": {" , "}}))
	require.False(t, hasInvalidLanguages(url.Values{}))
}

// TestStarterPacks_LanguagesOnTheWire sends a pack's languages, where they came from, and how they compare with
// the reader's, and its `language` only when its curator set one
func TestStarterPacks_LanguagesOnTheWire(t *testing.T) {

	list := starterPackTestList()
	list.Packs[0].Owner.RecommendsLanguage = "pt-BR"
	list.Packs[0].Languages = []string{"pt"}
	list.Packs[0].LanguagesFrom = model.StarterPackLanguagesFromList
	list.Packs[0].LanguageMatch = model.LanguageMatchYes

	encoded, err := json.Marshal(buildStarterPacks(starterPackTestHost, list)[0])
	require.NoError(t, err)

	wire := map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &wire))
	require.Equal(t, "pt", wire["language"])
	require.Equal(t, []any{"pt"}, wire["languages"])
	require.Equal(t, "list", wire["languages_from"])
	require.Equal(t, "match", wire["language_match"])

	// Languages taken from the owner are offered for ranking, but nobody declared them, so `language` is null
	list.Packs[0].Owner.RecommendsLanguage = ""
	list.Packs[0].LanguagesFrom = model.StarterPackLanguagesFromOwner
	list.Packs[0].LanguageMatch = model.LanguageMatchOther

	encoded, err = json.Marshal(buildStarterPacks(starterPackTestHost, list)[0])
	require.NoError(t, err)
	wire = map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &wire))
	require.Contains(t, wire, "language")
	require.Nil(t, wire["language"])
	require.Equal(t, "other", wire["language_match"])

	// A pack whose language is unknown carries no languages and no match
	list.Packs[0].Languages = nil
	list.Packs[0].LanguagesFrom = ""
	list.Packs[0].LanguageMatch = model.LanguageMatchUnknown

	encoded, err = json.Marshal(buildStarterPacks(starterPackTestHost, list)[0])
	require.NoError(t, err)
	wire = map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &wire))
	require.NotContains(t, wire, "languages")
	require.NotContains(t, wire, "language_match")
}

// TestCollection_Language writes the language the owner set for the list, as Mastodon's ISO 639-1 code, and
// null otherwise
func TestCollection_Language(t *testing.T) {

	owner := model.NewUser()
	owner.UserID, _ = primitive.ObjectIDFromHex("64b000000000000000000001")
	owner.Languages = []string{"en"} // what the owner reads never becomes the list's language

	read := func() any {
		encoded, err := json.Marshal(buildCollectionEntity(starterPackTestHost, &owner, nil, nil))
		require.NoError(t, err)
		wire := map[string]any{}
		require.NoError(t, json.Unmarshal(encoded, &wire))
		require.Contains(t, wire, "language")
		return wire["language"]
	}

	require.Nil(t, read())

	owner.RecommendsLanguage = "cy-GB"
	require.Equal(t, "cy", read())

	owner.RecommendsLanguage = "yue" // no two-letter code, so Mastodon's field stays null
	require.Nil(t, read())
}

// TestSuggestions_LanguagesOnlyOnRequest sends an account's languages in the extension only to a client that
// asked for Emissary's extras, and never invents an extension for an unknown language
func TestSuggestions_LanguagesOnlyOnRequest(t *testing.T) {

	candidate := model.SuggestionCandidate{ActorID: "https://remote.example/users/a", Sources: []string{model.SuggestionSourceMostFollowed}, Languages: []string{"pt"}, LanguageMatch: model.LanguageMatchYes}
	accounts := map[string]object.Account{candidate.ActorID: {ID: "a"}}

	asked := buildSuggestions([]model.SuggestionCandidate{candidate}, accounts, nil, 40)
	require.NotNil(t, asked[0].Emissary)
	require.Equal(t, []string{"pt"}, asked[0].Emissary.Languages)
	require.Equal(t, "match", asked[0].Emissary.LanguageMatch)

	encoded, err := json.Marshal(asked[0])
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"reason"`, "an extension that only carries languages has no reason")

	stripped := buildSuggestions(suggestionsWithoutLanguages([]model.SuggestionCandidate{candidate}), accounts, nil, 40)
	require.Nil(t, stripped[0].Emissary, "a stock client's suggestion is what it was")

	unknown := candidate
	unknown.Languages = nil
	unknown.LanguageMatch = model.LanguageMatchUnknown
	require.Nil(t, buildSuggestions([]model.SuggestionCandidate{unknown}, accounts, nil, 40)[0].Emissary)
}

// TestReadPreferencesUpdate reads Emissary's extension in every body shape a Mastodon client sends, and leaves
// the body exactly as it was for toot-echo
func TestReadPreferencesUpdate(t *testing.T) {

	// A form, as most clients send update_credentials
	body := "display_name=Ana&emissary%5Blanguages%5D%5B%5D=pt-BR&emissary%5Blanguages%5D%5B%5D=en&emissary%5Bregions%5D%5B%5D=sa"
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	update, err := readPreferencesUpdate(request, "emissary")
	require.NoError(t, err)
	require.Equal(t, []string{"pt-BR", "en"}, *update.Languages)
	require.Equal(t, []string{"sa"}, *update.Regions)

	restored, err := io.ReadAll(request.Body)
	require.NoError(t, err)
	require.Equal(t, body, string(restored), "the body reaches toot-echo byte for byte")

	// JSON
	body = `{"display_name": "Ana", "emissary": {"languages": ["cy"]}}`
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")

	update, err = readPreferencesUpdate(request, "emissary")
	require.NoError(t, err)
	require.Equal(t, []string{"cy"}, *update.Languages)
	require.Nil(t, update.Regions, "a list not sent is left alone")

	restored, _ = io.ReadAll(request.Body)
	require.Equal(t, body, string(restored))

	// Multipart, as a client sends it with an avatar; indexed keys too
	var buffer bytes.Buffer
	writer := multipart.NewWriter(&buffer)
	require.NoError(t, writer.WriteField("emissary[languages][0]", "ar"))
	require.NoError(t, writer.WriteField("emissary[languages][1]", "hi"))
	require.NoError(t, writer.Close())

	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", &buffer)
	request.Header.Set("Content-Type", writer.FormDataContentType())

	update, err = readPreferencesUpdate(request, "emissary")
	require.NoError(t, err)
	require.ElementsMatch(t, []string{"ar", "hi"}, *update.Languages)

	// No extension at all: nothing to do
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader("display_name=Ana"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	update, err = readPreferencesUpdate(request, "emissary")
	require.NoError(t, err)
	require.True(t, update.isEmpty())

	// An empty list is sent, and clears the choice
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/emissary/preferences", strings.NewReader(`{"languages": []}`))
	request.Header.Set("Content-Type", "application/json")
	update, err = readPreferencesUpdate(request, "")
	require.NoError(t, err)
	require.NotNil(t, update.Languages)
	require.Empty(t, *update.Languages)

	// Emissary's own path takes plain keys
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/emissary/preferences?languages[]=pt", nil)
	update, err = readPreferencesUpdate(request, "")
	require.NoError(t, err)
	require.Equal(t, []string{"pt"}, *update.Languages)

	// JSON whose list is not a list is refused
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/emissary/preferences", strings.NewReader(`{"languages": "pt"}`))
	request.Header.Set("Content-Type", "application/json")
	_, err = readPreferencesUpdate(request, "")
	require.Error(t, err)

	// A body past the bound is not read for the update, and still reaches toot-echo whole
	large := "display_name=" + strings.Repeat("a", preferencesMaxBody) + "&emissary%5Blanguages%5D%5B%5D=pt"
	request = httptest.NewRequest(http.MethodPatch, "/api/v1/accounts/update_credentials", strings.NewReader(large))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	update, err = readPreferencesUpdate(request, "emissary")
	require.ErrorIs(t, err, errPreferencesTooLarge)
	require.True(t, update.isEmpty())
	restored, _ = io.ReadAll(request.Body)
	require.Equal(t, large, string(restored))
}
