package convert

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestFeeds_CarryOnlyThePreview: JSON Feed and RSS/Atom items for a paywalled Stream carry its preview
// and a link to the rest, never the restricted body
func TestFeeds_CarryOnlyThePreview(t *testing.T) {

	stream := model.NewStream()
	stream.URL = "https://example.com/article"
	stream.Content = model.Content{Format: model.ContentFormatHTML, HTML: "<p>Free</p>"}
	stream.ContentRestricted = model.Content{Format: model.ContentFormatHTML, HTML: "<p>Paid</p>"}

	jsonItem := StreamToJsonFeed(stream)
	require.Contains(t, jsonItem.ContentHTML, "<p>Free</p>")
	require.Contains(t, jsonItem.ContentHTML, `href="https://example.com/article"`)
	require.NotContains(t, jsonItem.ContentHTML, "Paid")

	gorillaItem := StreamToGorillaFeed(stream)
	require.Contains(t, gorillaItem.Content, "<p>Free</p>")
	require.NotContains(t, gorillaItem.Content, "Paid")
}
