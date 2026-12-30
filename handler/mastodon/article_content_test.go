package mastodon

import (
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
)

const longFormBody = `<h2>Heading</h2><p>Text</p>` +
	`<figure><img src="https://cdn.example.com/a.png" alt="a" srcset="https://evil.example/2x.png 2x" onerror="alert(1)"><figcaption>cap</figcaption></figure>` +
	`<table><tr><td>cell</td></tr></table><hr><script>alert(2)</script>`

const longFormCleaned = `<h2>Heading</h2><p>Text</p>` +
	`<figure><img loading="lazy" referrerpolicy="no-referrer" src="https://cdn.example.com/a.png" alt="a"><figcaption>cap</figcaption></figure>` +
	`<table><tr><td>cell</td></tr></table><hr>`

func remoteDocument(kind string) streams.Document {
	return streams.NewDocument(map[string]any{"type": kind, "id": "https://remote.example/p/1", "content": longFormBody})
}

// A remote Article keeps its headings, pictures and tables, and a remote Note does not
func TestLongFormContent_FollowsTheDocumentType(t *testing.T) {

	article := remoteDocument("Article")
	note := remoteDocument("Note")

	cleaned := sanitizeEntity(object.Status{Content: longFormContent(article, article.Content())}, "").(object.Status)
	require.Equal(t, longFormCleaned, cleaned.Content)

	cleaned = sanitizeEntity(object.Status{Content: longFormContent(note, note.Content())}, "").(object.Status)
	require.NotContains(t, cleaned.Content, "<h2")
	require.NotContains(t, cleaned.Content, "<img")
	require.NotContains(t, cleaned.Content, "<table")
	require.Contains(t, cleaned.Content, "<p><strong>Heading</strong></p>")

	require.Equal(t, "", longFormContent(article, ""), "no content stays empty")
}

// The mark carries through every place a status is nested, and never reaches the client
func TestLongFormContent_NestedStatusesAndJSON(t *testing.T) {

	marked := convert.MarkLongForm(longFormBody)

	reblog := object.Status{ID: "1", Content: marked}
	outer := object.Status{ID: "2", Content: "<p>boost</p>", Reblog: &reblog}

	result := sanitizeEntity(outer, "").(object.Status)
	require.Equal(t, longFormCleaned, result.Reblog.Content)

	body, err := marshalJSON(object.Context{Descendants: []object.Status{{Content: marked}}}, "", nil)
	require.NoError(t, err)
	require.NotContains(t, string(body), "\\ue002", "the mark is never written")
	require.NotContains(t, string(body), "\uE002")
	require.Contains(t, string(body), `\u003ch2\u003eHeading\u003c/h2\u003e`)
	require.NotContains(t, string(body), "evil.example")
	require.NotContains(t, string(body), "alert")
}

// Only a status's own content honors the mark: bios, a card's html, and a content warning do not
func TestLongFormContent_OtherFieldsStayStrict(t *testing.T) {

	marked := convert.MarkLongForm(longFormBody)

	status := sanitizeEntity(object.Status{
		SpoilerText: marked,
		Account:     object.Account{Note: marked, Fields: []object.AccountField{{Name: "a", Value: marked}}},
		Card:        &object.PreviewCard{HTML: marked},
	}, "").(object.Status)

	require.NotContains(t, status.Account.Note, "<h2")
	require.NotContains(t, status.Account.Note, "<img")
	require.NotContains(t, status.Account.Fields[0].Value, "<img")
	require.NotContains(t, status.Card.HTML, "<img")
	require.NotContains(t, status.Card.HTML, "<h2")
	require.False(t, strings.ContainsRune(status.SpoilerText, '\uE002'))
}

// A marked status is still cleaned: nothing hostile comes through because the long-form list is in use
func TestLongFormContent_StillRemovesHostileMarkup(t *testing.T) {

	hostile := `<h2 onclick="alert(1)">t</h2><img src="data:image/svg+xml,<svg onload=alert(2)>"><img src="javascript:alert(3)"><svg onload="alert(4)"></svg><iframe src="https://evil.example"></iframe><a href="javascript:alert(5)">x</a><p style="position:fixed">y</p>`

	result := sanitizeEntity(object.Status{Content: convert.MarkLongForm(hostile)}, "").(object.Status)

	require.Equal(t, "<h2>t</h2>x<p>y</p>", result.Content)
}

// A local article's full text reaches a client only through the translation route, which marks it
func TestStreamContent(t *testing.T) {

	article := newTestArticle()
	article.Content = model.NewHTMLContent(longFormBody)

	translation := sanitizeEntity(object.Translation{Content: streamContent(&article)}, "").(object.Translation)
	require.Equal(t, longFormCleaned, translation.Content)

	post := model.NewStream()
	post.TemplateID = "outbox-message"
	post.SocialRole = "Note"
	post.Content = model.NewHTMLContent(longFormBody)

	translation = sanitizeEntity(object.Translation{Content: streamContent(&post)}, "").(object.Translation)
	require.NotContains(t, translation.Content, "<h2")
	require.NotContains(t, translation.Content, "<img")
}
