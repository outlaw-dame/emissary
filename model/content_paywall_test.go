package model

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestSplitPaywall_Markdown(t *testing.T) {

	raw := "# Title\n\nFree part.\n\n<!-- paywall -->\n\nPaid part.\n\nMore paid."
	preview, restricted, found := SplitPaywall(ContentFormatMarkdown, raw)

	require.True(t, found)
	require.Equal(t, "# Title\n\nFree part.", preview)
	require.Equal(t, "Paid part.\n\nMore paid.", restricted)

	// The marker is forgiving about case and spacing, but must stand on a line of its own
	_, _, found = SplitPaywall(ContentFormatMarkdown, "a\n  <!--PAYWALL-->  \nb")
	require.True(t, found)

	_, _, found = SplitPaywall(ContentFormatMarkdown, "a <!-- paywall --> b")
	require.False(t, found, "a marker inside a line of text is not a marker")

	// Only the first marker splits; a second one stays in the restricted body
	_, restricted, _ = SplitPaywall(ContentFormatHTML, "<p>a</p>\n<!-- paywall -->\n<p>b</p>\n<!-- paywall -->\n<p>c</p>")
	require.Equal(t, "<p>b</p>\n<!-- paywall -->\n<p>c</p>", restricted)
}

func TestSplitPaywall_NoMarker(t *testing.T) {

	for _, format := range []string{ContentFormatMarkdown, ContentFormatHTML, ContentFormatText, ContentFormatEditorJS} {
		raw := "no marker here"
		if format == ContentFormatEditorJS {
			raw = `{"time":1,"blocks":[{"type":"paragraph","data":{"text":"x"}}],"version":"2.31.5"}`
		}

		preview, restricted, found := SplitPaywall(format, raw)
		require.False(t, found, format)
		require.Equal(t, raw, preview, format)
		require.Empty(t, restricted, format)
	}
}

func TestSplitPaywall_EditorJS(t *testing.T) {

	raw := `{"time":1700000000,"blocks":[` +
		`{"id":"a","type":"paragraph","data":{"text":"Free"}},` +
		`{"id":"p","type":"paywall","data":{}},` +
		`{"id":"b","type":"paragraph","data":{"text":"Paid"}},` +
		`{"id":"c","type":"image","data":{"file":{"url":"/x.webp"}}}` +
		`],"version":"2.31.5"}`

	preview, restricted, found := SplitPaywall(ContentFormatEditorJS, raw)
	require.True(t, found)

	previewDoc := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(preview), &previewDoc))
	require.Equal(t, float64(1700000000), previewDoc["time"], "top-level keys are kept")
	require.Equal(t, "2.31.5", previewDoc["version"])
	require.Len(t, previewDoc["blocks"], 1)

	restrictedDoc := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(restricted), &restrictedDoc))
	require.Len(t, restrictedDoc["blocks"], 2)
	require.Equal(t, "2.31.5", restrictedDoc["version"])

	// Joining puts back one document with the marker in the same place
	joined := JoinPaywall(ContentFormatEditorJS, preview, restricted)
	again, rest, found := SplitPaywall(ContentFormatEditorJS, joined)
	require.True(t, found)
	require.JSONEq(t, preview, again)
	require.JSONEq(t, restricted, rest)

	joinedDoc := map[string]any{}
	require.NoError(t, json.Unmarshal([]byte(joined), &joinedDoc))
	require.Len(t, joinedDoc["blocks"], 4)
}

func TestSplitPaywall_EditorJSEdges(t *testing.T) {

	// A document that cannot be parsed is never split, so nothing moves behind the paywall by accident
	preview, restricted, found := SplitPaywall(ContentFormatEditorJS, `{"blocks":[`)
	require.False(t, found)
	require.Equal(t, `{"blocks":[`, preview)
	require.Empty(t, restricted)

	// A paywall first means an empty preview; last means an empty restricted body
	preview, restricted, found = SplitPaywall(ContentFormatEditorJS, `{"blocks":[{"type":"paywall","data":{}},{"type":"paragraph","data":{"text":"Paid"}}]}`)
	require.True(t, found)
	require.JSONEq(t, `{"blocks":[]}`, preview)
	require.Contains(t, restricted, "Paid")

	_, restricted, found = SplitPaywall(ContentFormatEditorJS, `{"blocks":[{"type":"paragraph","data":{"text":"Free"}},{"type":"paywall","data":{}}]}`)
	require.True(t, found)
	require.JSONEq(t, `{"blocks":[]}`, restricted)
}

func TestJoinPaywall(t *testing.T) {

	// Without a restricted body, the preview is returned exactly
	require.Equal(t, "just this", JoinPaywall(ContentFormatMarkdown, "just this", ""))
	require.Equal(t, `{"blocks":[]}`, JoinPaywall(ContentFormatEditorJS, `{"blocks":[]}`, ""))

	// Text formats round-trip through Split
	joined := JoinPaywall(ContentFormatMarkdown, "Free.", "Paid.")
	require.Equal(t, "Free.\n\n<!-- paywall -->\n\nPaid.", joined)
	preview, restricted, found := SplitPaywall(ContentFormatMarkdown, joined)
	require.True(t, found)
	require.Equal(t, "Free.", preview)
	require.Equal(t, "Paid.", restricted)

	// A broken restricted body never takes the editor down: the preview opens on its own
	require.Equal(t, `{"blocks":[]}`, JoinPaywall(ContentFormatEditorJS, `{"blocks":[]}`, `not json`))
}
