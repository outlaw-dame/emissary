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

// forgedBody is a post whose author typed the long-form mark in front of it, hoping for the richer list
const forgedBody = "\uE002" + longFormBody

// requireStrict checks that content was cleaned with Mastodon's list: no headings, pictures or tables, and
// no trace of the mark.
func requireStrict(t *testing.T, content string) {
	t.Helper()

	require.NotContains(t, content, "<h2")
	require.NotContains(t, content, "<img")
	require.NotContains(t, content, "<table")
	require.NotContains(t, content, "<figure")
	require.NotContains(t, content, "\uE002")
	require.Contains(t, content, "<p><strong>Heading</strong></p>", "the heading is flattened, as Mastodon shows it")
}

func newForgedStream(role string) model.Stream {
	stream := model.NewStream()
	stream.TemplateID = "outbox-message"
	stream.SocialRole = role
	stream.URL = "https://example.com/6aa28844953fd4bd9bb5638e"
	stream.Content = model.NewHTMLContent(forgedBody)
	return stream
}

func forgedDocument(kind string) streams.Document {
	return streams.NewDocument(map[string]any{"type": kind, "id": "https://remote.example/p/1", "content": forgedBody})
}

// A local post that starts with the mark is built by the real Stream.Toot and the builder's own step
func TestForgedMark_LocalNote(t *testing.T) {

	stream := newForgedStream("Note")
	status := stream.Toot("https://example.com")
	status.Content = streamStatusContent(status.Content, status.Tags, status.Mentions)

	require.NotContains(t, status.Content, "\uE002", "the builder removes the mark before the cleaner sees the content")

	cleaned := sanitizeEntity(status, "").(object.Status)
	requireStrict(t, cleaned.Content)
}

// A local post that is not an article never gets the richer list, even when it is nested in another status
func TestForgedMark_LocalNote_Nested(t *testing.T) {

	stream := newForgedStream("Note")
	inner := stream.Toot("https://example.com")
	inner.Content = streamStatusContent(inner.Content, inner.Tags, inner.Mentions)

	outer := object.Status{ID: "2", Content: "<p>boost</p>", Reblog: &inner, Quote: &object.Quote{QuotedStatus: &inner}}

	cleaned := sanitizeEntity(outer, "").(object.Status)
	requireStrict(t, cleaned.Reblog.Content)
	requireStrict(t, cleaned.Quote.QuotedStatus.Content)
}

// A remote Note that starts with the mark, built from a document and from a News Item
func TestForgedMark_RemoteNote(t *testing.T) {

	document := forgedDocument("Note")

	status := documentToStatus(document, object.Account{})
	require.NotContains(t, status.Content, "\uE002")
	requireStrict(t, sanitizeEntity(status, "").(object.Status).Content)

	// newsItemToStatus uses this same step to choose the content
	content := documentContent(document, nil)
	require.NotContains(t, content, "\uE002")
	requireStrict(t, sanitizeEntity(object.Status{Content: content}, "").(object.Status).Content)
}

// A remote Note whose body is only the mark is empty
func TestForgedMark_RemoteNote_OnlyTheMark(t *testing.T) {

	document := streams.NewDocument(map[string]any{"type": "Note", "id": "https://remote.example/p/2", "content": "\uE002"})
	require.Equal(t, "", documentToStatus(document, object.Account{}).Content)

	article := streams.NewDocument(map[string]any{"type": "Article", "id": "https://remote.example/p/3", "content": "\uE002\uE002"})
	require.Equal(t, "", documentToStatus(article, object.Account{}).Content, "an Article with nothing but marks has no content to mark")
}

// A genuine remote Article gets the richer list, and a forged mark on it adds nothing
func TestForgedMark_RemoteArticle(t *testing.T) {

	genuine := streams.NewDocument(map[string]any{"type": "Article", "id": "https://remote.example/p/4", "content": longFormBody})
	forged := forgedDocument("Article")

	for _, document := range []streams.Document{genuine, forged} {
		status := documentToStatus(document, object.Account{})
		require.True(t, strings.HasPrefix(status.Content, convert.LongFormMark), "the builder marks an Article")
		require.Equal(t, 1, strings.Count(status.Content, convert.LongFormMark), "one mark, put there by the builder")
		require.Equal(t, longFormCleaned, sanitizeEntity(status, "").(object.Status).Content)
	}
}

// A translation of a local post that starts with the mark, and of a genuine article
func TestForgedMark_Translation(t *testing.T) {

	note := newForgedStream("Note")
	translation := untranslated(&note)
	require.NotContains(t, translation.Content, "\uE002")
	requireStrict(t, sanitizeEntity(translation, "").(object.Translation).Content)

	article := newTestArticle()
	article.Content = model.NewHTMLContent(forgedBody)
	translation = untranslated(&article)
	require.Equal(t, longFormCleaned, sanitizeEntity(translation, "").(object.Translation).Content, "a genuine article still gets the richer list")
	require.Equal(t, "xx", translation.DetectedSourceLanguage)
	require.Equal(t, "No Translation Available.", translation.Provider)

	// A translation handed a forged mark directly is still cleaned as a Note, since only a builder marks
	direct := sanitizeEntity(object.Translation{Content: untranslated(&note).Content}, "").(object.Translation)
	requireStrict(t, direct.Content)
}

// An edit never reads the mark, so a status that carries one (a genuine article's) is cleaned with Mastodon's list
func TestForgedMark_Edit(t *testing.T) {

	for _, content := range []string{
		convert.MarkLongForm(longFormBody), // a genuine remote article's status
		forgedBody,                         // content with a mark typed in by the author
		documentToStatus(forgedDocument("Note"), object.Account{}).Content,
	} {
		edit := sanitizeEntity(statusEdit(object.Status{Content: content}), "").(object.StatusEdit)
		requireStrict(t, edit.Content)
	}
}

// A post from a Mastodon-compatible server (the hashtag timeline), and the post it quotes
func TestForgedMark_RemoteStatusFromAnotherServer(t *testing.T) {

	quoted := object.Status{URI: "https://remote.example/p/6", Content: forgedBody, Account: object.Account{URL: "https://remote.example/@a"}}
	remote := object.Status{
		URI:     "https://remote.example/p/5",
		Content: forgedBody,
		Account: object.Account{URL: "https://remote.example/@a"},
		Quote:   &object.Quote{State: "accepted", QuotedStatus: &quoted},
	}

	remapped, ok := remapRemoteStatus(remote)
	require.True(t, ok)
	require.NotContains(t, remapped.Content, "\uE002")
	require.NotContains(t, remapped.Quote.QuotedStatus.Content, "\uE002")

	cleaned := sanitizeEntity(remapped, "").(object.Status)
	requireStrict(t, cleaned.Content)
	requireStrict(t, cleaned.Quote.QuotedStatus.Content)
}

// Accounts, fields, cards and content warnings take no part in the mark
func TestForgedMark_AccountsAndCards(t *testing.T) {

	status := sanitizeEntity(object.Status{
		SpoilerText: forgedBody,
		Account:     object.Account{Note: forgedBody, Fields: []object.AccountField{{Name: "a", Value: forgedBody}}},
		Card:        &object.PreviewCard{HTML: forgedBody, Description: forgedBody},
	}, "").(object.Status)

	requireStrict(t, status.Account.Note)
	requireStrict(t, status.Account.Fields[0].Value)
	requireStrict(t, status.Card.HTML)
	require.NotContains(t, status.Card.Description, "\uE002")
	require.NotContains(t, status.SpoilerText, "\uE002")
}
