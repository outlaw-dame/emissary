package service

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestNewBookmarkSnapshot copies a post into plain text and keeps only web addresses
func TestNewBookmarkSnapshot(t *testing.T) {

	article := streams.NewDocument(mapof.Any{
		vocab.PropertyType:      vocab.ObjectTypeArticle,
		vocab.PropertyName:      "<b>A</b> <script>alert(1)</script>title",
		vocab.PropertyContent:   "<p>First paragraph.</p><p>Second " + strings.Repeat("word ", 200) + "</p>",
		vocab.PropertyPublished: "2026-11-30T12:00:00Z",
		vocab.PropertyAttributedTo: mapof.Any{
			vocab.PropertyID:   "https://remote.example/@writer",
			vocab.PropertyName: "Writer <i>Name</i>",
		},
		vocab.PropertyImage: "javascript:alert(1)",
	})

	kind, snapshot := NewBookmarkSnapshot(article, 1000)

	require.Equal(t, model.BookmarkKindArticle, kind)
	require.NotContains(t, snapshot.Title, "<")
	require.Contains(t, snapshot.Title, "title")
	require.Equal(t, "Writer Name", snapshot.AuthorName)
	require.Equal(t, "https://remote.example/@writer", snapshot.AuthorURL)
	require.Empty(t, snapshot.ImageURL, "a javascript: address is never kept")
	require.True(t, strings.HasPrefix(snapshot.Summary, "First paragraph."))
	require.LessOrEqual(t, utf8.RuneCountInString(snapshot.Summary), bookmarkSummaryLength)
	require.True(t, strings.HasSuffix(snapshot.Summary, "…"))
	require.Equal(t, time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC).Unix(), snapshot.Published)
	require.Equal(t, int64(1000), snapshot.TakenDate)

	// A Note is a note, and its summary wins over its content
	note := streams.NewDocument(mapof.Any{
		vocab.PropertyType:    vocab.ObjectTypeNote,
		vocab.PropertySummary: "Content warning",
		vocab.PropertyContent: "Hidden text",
		vocab.PropertyImage:   "https://remote.example/photo.webp",
	})

	kind, snapshot = NewBookmarkSnapshot(note, 1000)
	require.Equal(t, model.BookmarkKindNote, kind)
	require.Equal(t, "Content warning", snapshot.Summary)
	require.Equal(t, "https://remote.example/photo.webp", snapshot.ImageURL)
}
