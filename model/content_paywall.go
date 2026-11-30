package model

import (
	"encoding/json"
	"regexp"
	"strings"
)

// ContentPaywallBlock is the EditorJS block type that marks where a Stream's free preview ends.
// Everything above it is published everywhere; everything below it is the restricted body.
const ContentPaywallBlock = "paywall"

// ContentPaywallMarker is the line that marks the same place in MARKDOWN, HTML, and TEXT content.
// It is an HTML comment, so content that is never split still renders without it showing.
const ContentPaywallMarker = "<!-- paywall -->"

// paywallMarkerLine matches a line that holds only the paywall marker, in any case and spacing
var paywallMarkerLine = regexp.MustCompile(`(?im)^[ \t]*<!--[ \t]*paywall[ \t]*-->[ \t]*$`)

// SplitPaywall splits raw content at its first paywall marker.  It returns the free preview, the
// restricted remainder, and TRUE when a marker was found.  Without a marker the whole content is
// the preview and the remainder is empty.  A marker inside an EditorJS document is a block of
// type ContentPaywallBlock; in every other format it is a line holding only ContentPaywallMarker.
//
// An EditorJS document that cannot be parsed is returned whole as the preview, unsplit: the
// content service renders it (or refuses it) exactly as it would without a paywall, and nothing
// is moved behind the paywall that the author did not put there.
func SplitPaywall(format string, raw string) (preview string, restricted string, found bool) {

	if format == ContentFormatEditorJS {
		return splitEditorJSPaywall(raw)
	}

	location := paywallMarkerLine.FindStringIndex(raw)

	if location == nil {
		return raw, "", false
	}

	preview = strings.TrimRight(raw[:location[0]], " \t\r\n")
	restricted = strings.TrimLeft(raw[location[1]:], " \t\r\n")

	return preview, restricted, true
}

// JoinPaywall is the inverse of SplitPaywall: it puts the preview and the restricted body back
// into one document, with the marker between them, so an editor can show the whole piece.  With
// no restricted body it returns the preview unchanged.
func JoinPaywall(format string, preview string, restricted string) string {

	if restricted == "" {
		return preview
	}

	if format == ContentFormatEditorJS {
		return joinEditorJSPaywall(preview, restricted)
	}

	return strings.TrimRight(preview, " \t\r\n") + "\n\n" + ContentPaywallMarker + "\n\n" + strings.TrimLeft(restricted, " \t\r\n")
}

// editorJSDocument is an EditorJS document, keeping every top-level key it does not need to read
// (time, version, and anything a later EditorJS adds) exactly as it arrived
type editorJSDocument map[string]json.RawMessage

// editorJSBlock reads only a block's type, keeping the block itself byte for byte
type editorJSBlock struct {
	Type string `json:"type"`
}

func splitEditorJSPaywall(raw string) (string, string, bool) {

	document, blocks, ok := parseEditorJS(raw)

	if !ok {
		return raw, "", false
	}

	for index, block := range blocks {

		var header editorJSBlock

		if err := json.Unmarshal(block, &header); err != nil {
			continue
		}

		if header.Type != ContentPaywallBlock {
			continue
		}

		preview, previewOK := withBlocks(document, blocks[:index])
		restricted, restrictedOK := withBlocks(document, blocks[index+1:])

		if !previewOK || !restrictedOK {
			return raw, "", false
		}

		return preview, restricted, true
	}

	return raw, "", false
}

func joinEditorJSPaywall(preview string, restricted string) string {

	previewDocument, previewBlocks, previewOK := parseEditorJS(preview)
	_, restrictedBlocks, restrictedOK := parseEditorJS(restricted)

	// RULE: Never lose the restricted body in the editor.  If either half cannot be parsed, hand back
	// the preview so the editor still opens, and keep the stored restricted body untouched.
	if !previewOK || !restrictedOK {
		return preview
	}

	marker, _ := json.Marshal(map[string]any{"type": ContentPaywallBlock, "data": map[string]any{}})

	blocks := make([]json.RawMessage, 0, len(previewBlocks)+len(restrictedBlocks)+1)
	blocks = append(blocks, previewBlocks...)
	blocks = append(blocks, marker)
	blocks = append(blocks, restrictedBlocks...)

	result, ok := withBlocks(previewDocument, blocks)

	if !ok {
		return preview
	}

	return result
}

// parseEditorJS reads a document and its blocks.  An empty document has no blocks.
func parseEditorJS(raw string) (editorJSDocument, []json.RawMessage, bool) {

	document := editorJSDocument{}

	if strings.TrimSpace(raw) == "" {
		return document, nil, true
	}

	if err := json.Unmarshal([]byte(raw), &document); err != nil {
		return nil, nil, false
	}

	blocks := make([]json.RawMessage, 0)

	if value, exists := document["blocks"]; exists {
		if err := json.Unmarshal(value, &blocks); err != nil {
			return nil, nil, false
		}
	}

	return document, blocks, true
}

// withBlocks returns a copy of the document holding the provided blocks
func withBlocks(document editorJSDocument, blocks []json.RawMessage) (string, bool) {

	result := make(editorJSDocument, len(document)+1)

	for key, value := range document {
		result[key] = value
	}

	if blocks == nil {
		blocks = make([]json.RawMessage, 0)
	}

	encodedBlocks, err := json.Marshal(blocks)

	if err != nil {
		return "", false
	}

	result["blocks"] = encodedBlocks

	encoded, err := json.Marshal(result)

	if err != nil {
		return "", false
	}

	return string(encoded), true
}

// StripPaywall removes every paywall marker from raw content, keeping everything around them.  The
// restricted body is rendered from stripped content, because rendering stops at a marker.
func StripPaywall(format string, raw string) string {

	if format != ContentFormatEditorJS {
		return paywallMarkerLine.ReplaceAllString(raw, "")
	}

	document, blocks, ok := parseEditorJS(raw)

	if !ok {
		return raw
	}

	kept := make([]json.RawMessage, 0, len(blocks))

	for _, block := range blocks {

		var header editorJSBlock

		if err := json.Unmarshal(block, &header); err == nil && header.Type == ContentPaywallBlock {
			continue
		}

		kept = append(kept, block)
	}

	if len(kept) == len(blocks) {
		return raw
	}

	result, ok := withBlocks(document, kept)

	if !ok {
		return raw
	}

	return result
}
