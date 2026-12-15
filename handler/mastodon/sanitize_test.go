package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

const (
	evilHTML = `<p>hi</p><script>alert(1)</script><img src=x onerror="alert(2)"><a href="javascript:alert(3)">x</a>`
	evilText = `<script>alert(1)</script>name`
	evilURL  = "javascript:alert(1)"
)

// hostileStatus puts a payload in every remote-supplied field that a status carries
func hostileStatus() object.Status {

	return object.Status{
		ID:          "1",
		URL:         evilURL,
		Content:     evilHTML,
		SpoilerText: evilText,
		Text:        evilText,
		Account:     hostileAccount(),
		MediaAttachments: []object.MediaAttachment{
			{ID: "m", Description: evilText, URL: evilURL, PreviewURL: "data:text/html,x", RemoteURL: evilURL},
		},
		Mentions: []object.StatusMention{{ID: "a", Username: evilText, Acct: evilText, URL: evilURL}},
		Tags:     []object.StatusTag{{Name: evilText, URL: evilURL}},
		Emojis:   []object.CustomEmoji{{ShortCode: evilText, URL: evilURL, StaticURL: evilURL, Category: evilText}},
		Poll: &object.Poll{
			Options: []object.PollOption{{Title: evilText, VotesCount: 1}},
			Emojis:  []object.CustomEmoji{{ShortCode: evilText, URL: evilURL}},
		},
		Card: &object.PreviewCard{
			URL: evilURL, Title: evilText, Description: evilText, AuthorName: evilText, ProviderName: evilText,
			AuthorURL: evilURL, ProviderURL: evilURL, HTML: `<iframe src="https://evil.example"></iframe>` + evilHTML,
			Image: evilURL, EmbedURL: evilURL, ImageDescription: evilText,
			Authors: []object.PreviewCardAuthor{{Name: evilText, URL: evilURL, Account: &object.Account{DisplayName: evilText, Note: evilHTML}}},
		},
	}
}

func hostileAccount() object.Account {

	return object.Account{
		ID:           "a",
		Username:     evilText,
		Acct:         evilText,
		DisplayName:  evilText,
		Note:         evilHTML,
		URL:          evilURL,
		Avatar:       evilURL,
		AvatarStatic: evilURL,
		Header:       "data:image/svg+xml,<svg onload=alert(1)>",
		HeaderStatic: evilURL,
		Fields:       []object.AccountField{{Name: evilText, Value: evilHTML}},
		Emojis:       []object.CustomEmoji{{ShortCode: evilText, URL: evilURL}},
		Moved:        &object.Account{DisplayName: evilText, Note: evilHTML, URL: evilURL},
	}
}

// requireClean fails if anything from the hostile payloads survived in an encoded answer
func requireClean(t *testing.T, body string) {

	t.Helper()

	for _, banned := range []string{"<script", "alert(", "onerror", "javascript:", "data:", "<img", "<iframe", "evil.example"} {
		require.NotContains(t, strings.ToLower(body), banned)
	}
}

func encode(t *testing.T, value any) string {

	t.Helper()

	result, err := json.Marshal(sanitizeEntity(value, ""))
	require.NoError(t, err)

	// JSON escapes < and >, so decode the strings before looking at them
	var decoded any
	require.NoError(t, json.Unmarshal(result, &decoded))
	flat, err := json.Marshal(decoded)
	require.NoError(t, err)

	return strings.NewReplacer(`\u003c`, "<", `\u003e`, ">", `\u0026`, "&").Replace(string(flat))
}

func TestSanitizeEntity_EveryField(t *testing.T) {

	status := hostileStatus()
	reblogged := hostileStatus()
	status.Reblog = &reblogged
	status.Quote = &object.Quote{State: "accepted", QuotedStatus: &reblogged}

	edit := object.StatusEdit{
		Content: evilHTML, SpoilerText: evilText, Account: hostileAccount(),
		MediaAttachments: []object.MediaAttachment{{Description: evilText, URL: evilURL}},
		Poll:             &object.Poll{Options: []object.PollOption{{Title: evilText}}},
	}

	values := map[string]any{
		"status":            status,
		"status pointer":    &status,
		"statuses":          []object.Status{status},
		"account":           hostileAccount(),
		"accounts":          []object.Account{hostileAccount()},
		"notification":      object.Notification{Account: hostileAccount(), Status: &status},
		"notifications":     []object.Notification{{Account: hostileAccount(), Status: &status}},
		"conversation":      object.Conversation{Accounts: []object.Account{hostileAccount()}, LastStatus: status},
		"conversations":     []object.Conversation{{Accounts: []object.Account{hostileAccount()}, LastStatus: status}},
		"context":           object.Context{Ancestors: []object.Status{status}, Descendants: []object.Status{status}},
		"search":            object.Search{Accounts: []object.Account{hostileAccount()}, Statuses: []object.Status{status}, Hashtags: []object.Tag{{Name: evilText, URL: evilURL}}},
		"tag":               object.Tag{Name: evilText, URL: evilURL},
		"poll":              *status.Poll,
		"media":             status.MediaAttachments[0],
		"edit":              edit,
		"edits":             []object.StatusEdit{edit},
		"home entry":        homeEntry{Status: status},
		"home entries":      []homeEntry{{Status: status}},
		"collection":        collectionWithAccountsEntity{Accounts: []object.Account{hostileAccount()}},
		"suggestion":        suggestionEntity{Account: hostileAccount()},
		"suggestions":       []suggestionEntity{{Account: hostileAccount(), Emissary: &suggestionExtension{RecommendedBy: []object.Account{hostileAccount()}}}},
		"starter pack":      starterPackEntity{Name: evilText, Description: evilText, URL: evilURL, Account: &object.Account{DisplayName: evilText, Note: evilHTML}, Accounts: []object.Account{hostileAccount()}},
		"starter packs":     []starterPackEntity{{Name: evilText, Accounts: []object.Account{hostileAccount()}}},
		"nil status ptr":    (*object.Status)(nil),
		"nil account ptr":   (*object.Account)(nil),
		"empty conversions": []object.Status(nil),
	}

	for name, value := range values {
		t.Run(name, func(t *testing.T) {
			requireClean(t, encode(t, value))
		})
	}
}

func TestSanitizeStatus_KeepsGoodContent(t *testing.T) {

	content := `<p><span class="h-card"><a href="https://example.com/@alice" class="u-url mention" rel="nofollow noopener noreferrer" target="_blank">@<span>alice</span></a></span> hi<br>there <a href="https://example.com/tags/go" class="mention hashtag" rel="tag nofollow noopener noreferrer" target="_blank">#<span>go</span></a></p>`

	status := object.Status{
		ID: "1", URL: "https://example.com/@alice/1", Content: content, SpoilerText: "Tom & Jerry",
		Account:          object.Account{DisplayName: "Alice & Bob", Note: "<p>bio</p>", URL: "https://example.com/@alice", Avatar: "https://example.com/a.png"},
		MediaAttachments: []object.MediaAttachment{{URL: "https://example.com/m.png", Description: "a cat <3"}},
		Tags:             []object.StatusTag{{Name: "go", URL: "https://example.com/tags/go"}},
		Mentions:         []object.StatusMention{{ID: "a", Username: "alice", Acct: "alice@example.com", URL: "https://example.com/@alice"}},
	}

	result := cleaner{}.sanitizeStatus(status)

	require.Equal(t, status, result)
}

func TestSanitizeStatus_DoesNotChangeItsInput(t *testing.T) {

	status := hostileStatus()
	reblog := hostileStatus()
	status.Reblog = &reblog

	_ = cleaner{}.sanitizeStatus(status)

	require.Equal(t, hostileStatus().Content, status.Content)
	require.Equal(t, evilText, status.MediaAttachments[0].Description)
	require.Equal(t, evilText, status.Poll.Options[0].Title)
	require.Equal(t, evilText, status.Account.Fields[0].Name)
	require.Equal(t, evilText, status.Account.Emojis[0].ShortCode)
	require.Equal(t, evilHTML, status.Reblog.Content)
	require.Equal(t, evilURL, status.Card.URL)
}

func TestSanitizeEntity_LeavesOtherValuesAlone(t *testing.T) {

	value := map[string]string{"error": "<b>kept</b>"}
	require.Equal(t, value, sanitizeEntity(value, ""))
	require.Nil(t, sanitizeEntity(nil, ""))
}

// Nil slices stay nil so toot's NonNullSlice still writes them as []
func TestSanitizeStatus_KeepsEmptySlicesEmpty(t *testing.T) {

	result := cleaner{}.sanitizeStatus(object.Status{})
	encoded, err := json.Marshal(result)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `"media_attachments":[]`)
	require.Contains(t, string(encoded), `"mentions":[]`)
}

// The serializer is the one place every route's answer passes through
func TestJSONSerializer_CleansRemoteText(t *testing.T) {

	for _, indent := range []string{"", "  "} {

		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/timelines/home", nil), recorder)
		ctx.SetPath("/api/v1/timelines/home")

		require.NoError(t, JSONSerializer{}.Serialize(ctx, []object.Status{hostileStatus()}, indent))

		var decoded []object.Status
		require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded))
		require.Len(t, decoded, 1)
		require.Equal(t, "<p>hi</p>x", decoded[0].Content)
		requireClean(t, recorder.Body.String())
	}

	// Routes outside the Mastodon API are not touched
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/@me/whatever", nil), recorder)
	ctx.SetPath("/@me/:action")
	require.NoError(t, JSONSerializer{}.Serialize(ctx, hostileStatus(), ""))
	require.Contains(t, recorder.Body.String(), "alert")
}

// The streaming API encodes through marshalJSON, so it is cleaned too
func TestMarshalJSON_CleansRemoteText(t *testing.T) {

	result, err := marshalJSON(object.Notification{Account: hostileAccount(), Status: &object.Status{Content: evilHTML}}, "")
	require.NoError(t, err)
	requireClean(t, string(result))
}

// A hostile or relative image link is dropped, and the account gets the server's default image in its
// place, because a blank avatar or header makes Ice Cubes fail the whole timeline
func TestSanitizeEntity_KeepsAccountImagesNonEmpty(t *testing.T) {

	const host = "https://example.com"

	for name, value := range map[string]any{
		"account":       hostileAccount(),
		"account list":  []object.Account{hostileAccount()},
		"status author": object.Status{Account: hostileAccount()},
		"notification":  object.Notification{Account: hostileAccount()},
	} {
		t.Run(name, func(t *testing.T) {

			encoded, err := json.Marshal(sanitizeEntity(value, host))
			require.NoError(t, err)

			body := string(encoded)
			require.NotContains(t, body, `"avatar":""`)
			require.NotContains(t, body, `"avatar_static":""`)
			require.NotContains(t, body, `"header":""`)
			require.NotContains(t, body, `"header_static":""`)
			require.Contains(t, body, host+model.MastodonDefaultAvatarPath)
			require.Contains(t, body, host+model.MastodonDefaultHeaderPath)
			requireClean(t, body)
		})
	}

	// A real image is never replaced
	account := hostileAccount()
	account.Avatar = "https://cdn.example.net/me.png"
	result := sanitizeEntity(account, host).(object.Account)
	require.Equal(t, "https://cdn.example.net/me.png", result.Avatar)

	// With no host to name, the link is dropped and left blank rather than guessed
	result = sanitizeEntity(hostileAccount(), "").(object.Account)
	require.Equal(t, "", result.Header)
}

// The serializer names the server through its Host function, and without one leaves images as they were
func TestJSONSerializer_RestoresDefaultImages(t *testing.T) {

	serializer := JSONSerializer{Host: func(*http.Request) string { return "https://example.com" }}

	e := echo.New()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/accounts/a", nil)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(request, recorder)
	ctx.SetPath("/api/v1/accounts/:id")

	require.NoError(t, serializer.Serialize(ctx, hostileAccount(), ""))
	require.Contains(t, recorder.Body.String(), "https://example.com"+model.MastodonDefaultAvatarPath)
	require.NotContains(t, recorder.Body.String(), `"avatar":""`)
}

// Plain text is decoded one level, so an escaped entity in a name shows as the text it spells
// and never turns into markup that a second decode would create
func TestSanitizeEntity_TextIsDecodedOnce(t *testing.T) {

	for input, want := range map[string]string{
		"&amp;lt;img&gt;":  "&lt;img>",
		"a &amp;amp; b":    "a &amp; b",
		"Fish &amp; Chips": "Fish & Chips",
	} {
		account := sanitizeEntity(object.Account{DisplayName: input}, "").(object.Account)
		require.Equal(t, want, account.DisplayName, input)
	}
}

// A card from a trends route, and a translation, are cleaned like every other entity
func TestSanitizeEntity_CardAndTranslation(t *testing.T) {

	card := sanitizeEntity(object.PreviewCard{Title: evilText, Description: evilText, HTML: evilHTML, URL: evilURL, Image: evilURL}, "").(object.PreviewCard)
	require.Equal(t, "name", card.Title)
	require.Equal(t, "", card.URL)
	require.Equal(t, "", card.Image)
	require.Equal(t, "<p>hi</p>x", card.HTML, "the script and image go, and a link with an unsafe address keeps only its text")

	cards := sanitizeEntity([]object.PreviewCard{{Title: evilText}}, "").([]object.PreviewCard)
	require.Equal(t, "name", cards[0].Title)

	translation := sanitizeEntity(object.Translation{Content: evilHTML, Provider: evilText}, "").(object.Translation)
	require.NotContains(t, translation.Content, "script")
	require.NotContains(t, translation.Content, "onerror")
	require.Equal(t, "name", translation.Provider)
}
