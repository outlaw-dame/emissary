package service

import (
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/html"
)

// bookmarkSummaryLength is the most text a snapshot keeps from a post, in runes
const bookmarkSummaryLength = 280

// bookmarkTitleLength is the most text a snapshot keeps from a title or a name, in runes
const bookmarkTitleLength = 200

// NewBookmarkSnapshot copies a post into plain text.  Every field is stripped of HTML and cut to
// length, and every URL must be http(s), so the list can show it without trusting the post's server.
// The author is read from the document as delivered, and loaded only when it is a bare ID.
func NewBookmarkSnapshot(document streams.Document, nowSeconds int64) (string, model.BookmarkSnapshot) {

	kind := model.BookmarkKindNote

	if document.Type() == vocab.ObjectTypeArticle {
		kind = model.BookmarkKindArticle
	}

	summary := document.Summary()

	if summary == "" {
		summary = document.Content()
	}

	author := document.AttributedTo()

	if author.Name() == "" {
		if loaded, err := author.Load(); err == nil {
			author = loaded
		}
	}

	snapshot := model.BookmarkSnapshot{
		Title:      bookmarkText(document.Name(), bookmarkTitleLength),
		Summary:    bookmarkText(summary, bookmarkSummaryLength),
		AuthorName: bookmarkText(author.Name(), bookmarkTitleLength),
		AuthorURL:  webURL(firstNonEmpty(author.URL(), author.ID())),
		ImageURL:   webURL(document.Image().URL()),
		TakenDate:  nowSeconds,
	}

	if published := document.Published(); !published.IsZero() {
		snapshot.Published = published.Unix()
	}

	if updated := document.Updated(); !updated.IsZero() {
		snapshot.Updated = updated.Unix()
	}

	return kind, snapshot
}

// plainText strips HTML, collapses whitespace, and cuts the result to at most maxRunes runes,
// ending in an ellipsis when it cut anything
func bookmarkText(value string, maxRunes int) string {

	value = strings.TrimSpace(html.CollapseWhitespace(html.ToText(value)))

	if utf8.RuneCountInString(value) <= maxRunes {
		return value
	}

	runes := []rune(value)
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

// webURL returns the value only when it is an absolute http(s) URL, so a snapshot never carries a
// javascript: or data: address into an href or src
func webURL(value string) string {

	parsed, err := url.Parse(value)

	if (err != nil) || (parsed.Host == "") {
		return ""
	}

	if (parsed.Scheme != "http") && (parsed.Scheme != "https") {
		return ""
	}

	return value
}
