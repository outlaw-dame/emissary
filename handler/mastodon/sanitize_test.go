package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

const (
	evilHTML = `<p>hi</p><script>alert(1)</script><img src=x onerror="alert(2)"><a href="javascript:alert(3)">x</a>`
	evilText = "\u202ena\x00me\x1b" // plain text: control and bidi override characters go, and nothing else changes
	evilURL  = "javascript:alert(1)"
)

// hostileStatus puts a payload in every remote-supplied field that a status carries
func hostileStatus() object.Status {

	return object.Status{
		ID:          "1",
		URL:         evilURL,
		URI:         evilURL,
		Content:     evilHTML,
		SpoilerText: evilText,
		Text:        evilText,
		Account:     hostileAccount(),
		MediaAttachments: []object.MediaAttachment{
			{ID: "m", Description: evilText, URL: evilURL, PreviewURL: "data:text/html,x", RemoteURL: evilURL, Blurhash: evilHTML},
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
			Image: evilURL, EmbedURL: evilURL, ImageDescription: evilText, Blurhash: evilHTML,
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

	for _, banned := range []string{"<script", "alert(", "onerror", "javascript:", "data:", "<img", "<iframe", "evil.example", "\u202e", "\x00", `\u0000`, `\u001b`, "\x1b"} {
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

// realMarkup is a post as Emissary writes it for the API: its own mention and hashtag markup, made by
// markMentionLinks and markHashtagLinks, plus a link and emoji
func realMarkup(t *testing.T) string {

	t.Helper()

	mentions := []object.StatusMention{{ID: "a", Username: "bob", Acct: "bob@example.com", URL: "https://example.com/@bob"}}
	tags := []object.StatusTag{{Name: "go", URL: "https://example.net/tags/go"}}

	content := `<p>hi @bob@example.com <a href="https://example.net/old/go">#go</a> see <a href="https://example.org/a?b=1&amp;c=2">this</a> ` + "\U0001F469\u200D\U0001F469\u200D\U0001F467 \u2764\uFE0F \U0001F1EF\U0001F1F5" + `<br>日本語 مرحبا</p>`
	content = markHashtagLinks(markMentionLinks(content, mentions), tags)

	require.Contains(t, content, `class="u-url mention"`, "the fixture must carry Emissary's mention markup")
	require.Contains(t, content, `rel="tag"`, "the fixture must carry Emissary's hashtag markup")

	return content
}

// Emissary's own markup survives cleaning with its text, links, classes and emoji intact.  The links gain the
// rel and target that every link in the API carries, and a second pass changes nothing.
func TestSanitizeStatus_KeepsRealMarkup(t *testing.T) {

	const untrusted = `rel="nofollow noreferrer noopener" target="_blank"`

	content := realMarkup(t)

	want := `<p>hi <span class="h-card"><a class="u-url mention" href="https://example.com/@bob" ` + untrusted + `>@<span>bob</span></a></span> ` +
		`<a href="https://example.net/tags/go" class="mention hashtag" rel="tag nofollow noreferrer noopener" target="_blank">#go</a> ` +
		`see <a href="https://example.org/a?b=1&amp;c=2" ` + untrusted + `>this</a> ` +
		"\U0001F469\u200D\U0001F469\u200D\U0001F467 \u2764\uFE0F \U0001F1EF\U0001F1F5<br/>日本語 مرحبا</p>"

	status := object.Status{
		ID: "1", URL: "https://example.com/@alice/1", URI: "https://example.com/users/alice/statuses/1", Content: content, SpoilerText: "Tom & Jerry",
		Account:          object.Account{DisplayName: "Alice & Bob", Note: "<p>bio</p>", URL: "https://example.com/@alice", Avatar: "https://example.com/a.png"},
		MediaAttachments: []object.MediaAttachment{{URL: "https://example.com/m.png", Description: "a cat <3", Blurhash: "LEHV6nWB2yk8pyo0adR*.7kCMdnj"}},
		Tags:             []object.StatusTag{{Name: "go", URL: "https://example.net/tags/go"}},
		Mentions:         []object.StatusMention{{ID: "a", Username: "bob", Acct: "bob@example.com", URL: "https://example.com/@bob"}},
	}

	result := cleaner{}.sanitizeStatus(status)
	require.Equal(t, want, result.Content)

	// Everything but the post's markup comes back exactly as it went in
	result.Content = content
	require.Equal(t, status, result)

	// A second pass has nothing left to change
	again := cleaner{}.sanitizeStatus(cleaner{}.sanitizeStatus(status))
	require.Equal(t, want, again.Content)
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

	result, err := marshalJSON(object.Notification{Account: hostileAccount(), Status: &object.Status{Content: evilHTML}}, "", nil)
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

// Plain text is never parsed as markup or decoded: what a person typed is what the client gets, and the client escapes it
func TestSanitizeEntity_PlainTextIsNotParsed(t *testing.T) {

	for _, input := range []string{
		"x<y and y>z", "a<b", "AT&copy", "AT&copy;", "&amp;lt;img&gt;", "a &amp;amp; b", "Fish & Chips",
		"<script>alert(1)</script>name", "<b>bold</b>", "<3 you", "👩‍👩‍👧 café مرحبا",
	} {
		status := sanitizeEntity(object.Status{SpoilerText: input, Text: input, Account: object.Account{DisplayName: input}}, "").(object.Status)
		require.Equal(t, input, status.SpoilerText)
		require.Equal(t, input, status.Text)
		require.Equal(t, input, status.Account.DisplayName)
	}

	// A decoded numeric entity is not a character anyone typed, so it is not decoded either
	account := sanitizeEntity(object.Account{DisplayName: "a&#1;b&#x202e;c"}, "").(object.Account)
	require.Equal(t, "a&#1;b&#x202e;c", account.DisplayName)
}

// Control and bidi override characters go from every plain text field, and the characters that
// emoji and Persian or Indic names need stay
func TestSanitizeEntity_PlainTextControlCharacters(t *testing.T) {

	dirty := "a\x00b\u202ec\u2066d\u2069e\x7ff\u0085g"
	account := sanitizeEntity(object.Account{DisplayName: dirty}, "").(object.Account)
	require.Equal(t, "abcdefg", account.DisplayName)

	keep := "می\u200cخواهم 👨\u200d👩\u200d👧 क्\u200dष ❤\ufe0f"
	account = sanitizeEntity(object.Account{DisplayName: keep}, "").(object.Account)
	require.Equal(t, keep, account.DisplayName)
}

// The reactor path no longer cleans on its own, so the text is cleaned exactly once, by the serializer
func TestSanitizeEntity_CleansOnce(t *testing.T) {

	account := sanitizeEntity(object.Account{Note: `<p>&amp;lt;b&amp;gt;</p>`}, "").(object.Account)
	require.Equal(t, `<p>&amp;lt;b&amp;gt;</p>`, account.Note)
}

// An account's note is cleaned once for a whole response, however many posts carry it
func TestSanitizeEntity_RemembersNotes(t *testing.T) {

	note := strings.Repeat(`<p>bio <script>x</script></p>`, 100)
	statuses := make([]object.Status, 40)

	for index := range statuses {
		statuses[index].Account.Note = note
	}

	c := cleaner{notes: map[string]string{}}
	result := c.walk(statuses).([]object.Status)

	require.Len(t, c.notes, 1)

	for _, status := range result {
		require.NotContains(t, status.Account.Note, "script")
		require.Equal(t, result[0].Account.Note, status.Account.Note)
	}

	// A cleaner made without a memo still works
	require.NotContains(t, cleaner{}.sanitizeAccount(object.Account{Note: note}).Note, "script")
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

// A note and a profile field are cut at their own, lower limits, not at the general one for a post
func TestSanitizeAccount_CapsNotesAndFields(t *testing.T) {

	long := func(size int) string {
		return "<p>" + strings.Repeat("a", size) + "</p>"
	}

	account := cleaner{}.sanitizeAccount(object.Account{
		Note:   long(3 * convert.MastodonMaxBio),
		Fields: []object.AccountField{{Name: "n", Value: long(3 * convert.MastodonMaxField)}},
	})

	// The closing tag the cleaner adds back is the only thing over the cap
	require.LessOrEqual(t, len(account.Note), convert.MastodonMaxBio+8)
	require.Greater(t, len(account.Note), convert.MastodonMaxBio-8, "a note under the cap is kept whole")
	require.LessOrEqual(t, len(account.Fields[0].Value), convert.MastodonMaxField+8)
	require.Greater(t, len(account.Fields[0].Value), convert.MastodonMaxField-8)

	// Anything under the cap is untouched
	short := cleaner{}.sanitizeAccount(object.Account{Note: long(1000), Fields: []object.AccountField{{Value: long(1000)}}})
	require.Equal(t, long(1000), short.Note)
	require.Equal(t, long(1000), short.Fields[0].Value)

	// The same cap holds when the note comes from the memo
	memo := cleaner{notes: map[string]string{}}
	require.Equal(t, memo.bio(long(3*convert.MastodonMaxBio)), memo.bio(long(3*convert.MastodonMaxBio)))
	require.LessOrEqual(t, len(memo.bio(long(3*convert.MastodonMaxBio))), convert.MastodonMaxBio+8)
}

// A document with no id of its own gets its address as the media id (see mediaAttachments), so an unsafe
// address must not come back as an id after it was blanked as a URL.  A web address, or any other id, is kept.
func TestSanitizeMedia_IDMadeFromAnUnsafeAddress(t *testing.T) {

	for _, unsafe := range []string{evilURL, "data:text/html,<script>alert(1)</script>", " JavaScript:alert(1)", "vbscript:msgbox(1)"} {
		result := cleaner{}.sanitizeMedia(object.MediaAttachment{ID: unsafe, URL: unsafe, PreviewURL: unsafe})
		require.Empty(t, result.URL)
		require.NotContains(t, strings.ToLower(result.ID), "script", unsafe)
		require.NotContains(t, strings.ToLower(result.ID), ":", unsafe)
		require.NotEmpty(t, result.ID, "the media keeps an opaque id: %q", unsafe)
	}

	// The same address always gives the same id, and different addresses give different ids
	first := cleaner{}.sanitizeMedia(object.MediaAttachment{ID: evilURL}).ID
	require.Equal(t, first, cleaner{}.sanitizeMedia(object.MediaAttachment{ID: evilURL}).ID)
	require.NotEqual(t, first, cleaner{}.sanitizeMedia(object.MediaAttachment{ID: "javascript:alert(2)"}).ID)

	for _, safe := range []string{"https://example.com/m.png", "6b2205c82c7a3ee657dfa016", "a1b2c3"} {
		require.Equal(t, safe, cleaner{}.sanitizeMedia(object.MediaAttachment{ID: safe}).ID)
	}
}
