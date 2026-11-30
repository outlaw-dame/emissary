package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestContent_Format_PaywallFailsClosed: content that still holds a paywall marker (its Template
// never split it) renders only the preview, in every format, so Content.HTML -- what every channel
// publishes -- never carries the paid part.  An EditorJS marker block also no longer empties the
// whole article, which an unknown block type used to do.
func TestContent_Format_PaywallFailsClosed(t *testing.T) {

	service := editorJSContent()

	editorJS := service.New(model.ContentFormatEditorJS, `{"blocks":[
		{"type":"paragraph","data":{"text":"Free"}},
		{"type":"paywall","data":{}},
		{"type":"paragraph","data":{"text":"Paid"}}
	]}`)
	require.Equal(t, "<p>Free</p>", editorJS.HTML)

	markdown := service.New(model.ContentFormatMarkdown, "Free\n\n<!-- paywall -->\n\nPaid")
	require.Contains(t, markdown.HTML, "Free")
	require.NotContains(t, markdown.HTML, "Paid")

	html := service.New(model.ContentFormatHTML, "<p>Free</p>\n<!-- paywall -->\n<p>Paid</p>")
	require.Contains(t, html.HTML, "Free")
	require.NotContains(t, html.HTML, "Paid")

	text := service.New(model.ContentFormatText, "Free\n<!-- paywall -->\nPaid")
	require.NotContains(t, text.HTML, "Paid")

	hardWraps := service.NewHardWraps("Free\n<!-- paywall -->\nPaid")
	require.NotContains(t, hardWraps.HTML, "Paid")

	// Raw keeps everything: only an editor reads it
	require.Contains(t, markdown.Raw, "Paid")
}

// TestContent_Format_StrippedRestrictedBodyRendersWhole: the restricted body is rendered from
// stripped content, so a second marker inside it does not cut it short
func TestContent_Format_StrippedRestrictedBodyRendersWhole(t *testing.T) {

	service := editorJSContent()

	_, restricted, found := model.SplitPaywall(model.ContentFormatEditorJS, `{"blocks":[
		{"type":"paragraph","data":{"text":"Free"}},
		{"type":"paywall","data":{}},
		{"type":"paragraph","data":{"text":"Paid one"}},
		{"type":"paywall","data":{}},
		{"type":"paragraph","data":{"text":"Paid two"}}
	]}`)
	require.True(t, found)

	content := service.New(model.ContentFormatEditorJS, model.StripPaywall(model.ContentFormatEditorJS, restricted))
	require.Equal(t, "<p>Paid one</p><p>Paid two</p>", content.HTML)

	markdown := model.StripPaywall(model.ContentFormatMarkdown, "One\n<!-- paywall -->\nTwo")
	require.NotContains(t, markdown, "paywall")
}
