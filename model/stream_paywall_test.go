package model

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestStream_PublishedContentHTML: public channels carry the preview and, for a paywalled Stream, a
// link to the rest, and never the restricted body
func TestStream_PublishedContentHTML(t *testing.T) {

	stream := NewStream()
	stream.URL = `https://example.com/article?a=1&b="x"`
	stream.Content = Content{Format: ContentFormatHTML, HTML: "<p>Free</p>"}

	require.Equal(t, "<p>Free</p>", stream.PublishedContentHTML(), "no paywall: the body as it is")
	require.Equal(t, "<p>Free</p>", stream.SummaryOrContent())

	stream.ContentRestricted = Content{Format: ContentFormatHTML, HTML: "<p>Paid</p>"}
	published := stream.PublishedContentHTML()

	require.True(t, stream.HasRestrictedContent())
	require.NotContains(t, published, "Paid")
	require.Contains(t, published, "<p>Free</p>")
	require.Contains(t, published, `href="https://example.com/article?a=1&amp;b=&#34;x&#34;"`, "the URL is escaped")
	require.Equal(t, published, stream.SummaryOrContent())
	require.NotContains(t, stream.Toot("https://example.com").Content, "Paid")

	// A restricted body of whitespace is no paywall
	stream.ContentRestricted.HTML = "  \n"
	require.False(t, stream.HasRestrictedContent())
}
