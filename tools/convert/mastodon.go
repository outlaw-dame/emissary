package convert

import (
	"html"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/microcosm-cc/bluemonday"
)

// The limits below keep the cost of cleaning one value bounded no matter what a remote
// server sends.  Anything past them is cut off, not rejected, so one oversized post
// cannot break a whole timeline.
const (
	// MastodonMaxHTML is the most bytes of markup kept from one HTML field
	MastodonMaxHTML = 256 * 1024

	// MastodonMaxText is the most bytes kept from one plain text field
	MastodonMaxText = 16 * 1024

	// MastodonMaxDepth is how deeply markup may nest.  Deeper markup is only ever an attack
	// on a client's HTML renderer, so it is flattened to plain text.
	MastodonMaxDepth = 64
)

// Mastodon's own allowlist for the classes it keeps: microformats, plus the few words it uses itself
const mastodonClassName = `(?:(?:h|p|u|dt|e)-[a-z0-9-]+|mention|hashtag|ellipsis|invisible|quote-inline)`

var (
	mastodonClasses = regexp.MustCompile(`^` + mastodonClassName + `(?: ` + mastodonClassName + `)*$`)
	mastodonDigits  = regexp.MustCompile(`^[0-9]{1,9}$`)
	mastodonNo      = regexp.MustCompile(`^(?:no|yes)$`)

	// Mastodon has no headings, and shows one as a bold paragraph
	headingOpen  = regexp.MustCompile(`(?i)<h[1-6](?:\s[^>]*)?>`)
	headingClose = regexp.MustCompile(`(?i)</h[1-6]\s*>`)

	// The policy is built once and shared.  A bluemonday policy is safe for concurrent use.
	mastodonPolicy = sync.OnceValue(newMastodonPolicy)
	textPolicy     = sync.OnceValue(bluemonday.StrictPolicy)
)

// newMastodonPolicy builds the same allowlist that Mastodon applies to remote posts (its
// MASTODON_STRICT config): basic text markup and links, and nothing that can run code or load
// something on its own.
func newMastodonPolicy() *bluemonday.Policy {

	policy := bluemonday.NewPolicy()

	policy.AllowElements("p", "br", "span", "a", "abbr", "del", "s", "pre", "blockquote", "code", "b", "strong", "u", "i", "em", "ul", "ol", "li", "ruby", "rt", "rp")

	policy.AllowAttrs("href").OnElements("a")
	policy.AllowAttrs("rel").Matching(bluemonday.SpaceSeparatedTokens).OnElements("a")
	policy.AllowAttrs("class").Matching(mastodonClasses).OnElements("a", "span")
	policy.AllowAttrs("translate").Matching(mastodonNo).OnElements("a", "span")
	policy.AllowAttrs("title").OnElements("abbr")
	policy.AllowAttrs("cite").OnElements("blockquote")
	policy.AllowAttrs("start").Matching(mastodonDigits).OnElements("ol")
	policy.AllowAttrs("reversed").Matching(regexp.MustCompile(`^(?:|reversed)$`)).OnElements("ol")
	policy.AllowAttrs("value").Matching(mastodonDigits).OnElements("li")

	// Links must be absolute and use a safe scheme.  No javascript:, data: or vbscript: URL gets through.
	policy.AllowURLSchemes("http", "https", "mailto")
	policy.AllowRelativeURLs(false)

	// Every link is marked as untrusted.  A rel of "tag" or "me" is kept and these are added to it.
	policy.RequireNoFollowOnLinks(true)
	policy.RequireNoReferrerOnLinks(true)
	policy.AddTargetBlankToFullyQualifiedLinks(true)

	// Drop the contents of these elements, not just their tags
	policy.SkipElementsContent("script", "style", "svg", "math", "template", "textarea", "title", "head", "iframe", "object", "embed", "noscript", "select", "option")

	return policy
}

// MastodonHTML cleans markup from another server so that it is safe to hand to a Mastodon client.
// It keeps the allowlist that Mastodon uses (paragraphs, line breaks, links, mentions and hashtags,
// basic formatting), turns headings into bold paragraphs as Mastodon does, and removes everything else, including scripts, styles, forms, frames, event
// attributes and unsafe URLs.  Input is capped at MastodonMaxHTML bytes and nesting at
// MastodonMaxDepth levels, so the work done for one value stays bounded.
func MastodonHTML(value string) string {

	if value == "" {
		return ""
	}

	value = cleanRunes(truncate(value, MastodonMaxHTML))

	if strings.Contains(value, "<h") || strings.Contains(value, "<H") {
		value = headingClose.ReplaceAllString(headingOpen.ReplaceAllString(value, "<p><strong>"), "</strong></p>")
	}

	result := mastodonPolicy().Sanitize(value)

	if markupDepth(result) > MastodonMaxDepth {
		return "<p>" + textPolicy().Sanitize(value) + "</p>"
	}

	return result
}

// MastodonText cleans a value that Mastodon treats as plain text (display names, content warnings,
// alt text, poll options, and so on).  Markup is removed and the result is not HTML-escaped, since
// the client does its own escaping.  Control characters are dropped and the length is capped.
func MastodonText(value string) string {

	if value == "" {
		return ""
	}

	value = cleanRunes(truncate(value, MastodonMaxText))

	// Most plain values have no markup or entities, so skip the parser for them
	if !strings.ContainsAny(value, "<>&") {
		return value
	}

	return html.UnescapeString(textPolicy().Sanitize(value))
}

// MastodonURL returns the value if it is a plain web address, and an empty string for anything else.
// A scheme other than http and https (javascript:, data:, and so on) is never passed along.
func MastodonURL(value string) string {

	if value == "" {
		return ""
	}

	if len(value) > 2048 || strings.ContainsFunc(value, unicode.IsControl) {
		return ""
	}

	parsed, err := url.Parse(value)

	if err != nil {
		return ""
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		return value
	}

	return ""
}

// truncate cuts a string to at most limit bytes without splitting a character
func truncate(value string, limit int) string {

	if len(value) <= limit {
		return value
	}

	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}

	return value[:limit]
}

// cleanRunes replaces invalid UTF-8 and drops control characters (null bytes included).  Line
// breaks and tabs are kept.
func cleanRunes(value string) string {

	clean := true

	for _, char := range value {
		if char == utf8.RuneError || isStripped(char) {
			clean = false
			break
		}
	}

	if clean {
		return value
	}

	var builder strings.Builder
	builder.Grow(len(value))

	for _, char := range strings.ToValidUTF8(value, "") {
		if !isStripped(char) {
			builder.WriteRune(char)
		}
	}

	return builder.String()
}

// isStripped returns TRUE for characters that no post needs: C0 and C1 controls, and the
// byte-order and non-character code points.
func isStripped(char rune) bool {

	if char == '\n' || char == '\t' || char == '\r' {
		return false
	}

	return unicode.IsControl(char) || char == 0xFFFE || char == 0xFFFF || char == 0xFEFF
}

// markupDepth returns the deepest element nesting in markup that the policy has already cleaned
func markupDepth(markup string) int {

	depth := 0
	deepest := 0

	for index := 0; index < len(markup); index++ {

		if markup[index] != '<' {
			continue
		}

		rest := markup[index+1:]

		switch {
		case strings.HasPrefix(rest, "/"):
			depth--
		case strings.HasPrefix(rest, "br"):
			// A line break has no closing tag
		default:
			depth++
			deepest = max(deepest, depth)
		}
	}

	return deepest
}
