package convert

import (
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"github.com/benpate/uri"
	"github.com/microcosm-cc/bluemonday"
	"golang.org/x/net/html"
	"golang.org/x/net/idna"
)

// The limits below keep the cost of cleaning one value bounded no matter what a remote
// server sends.  Anything past them is cut off, not rejected, so one oversized post
// cannot break a whole timeline.
const (
	// MastodonMaxHTML is the most bytes of markup kept from one HTML field
	MastodonMaxHTML = 256 * 1024

	// MastodonMaxBio is the most bytes kept from an account's note.  Mastodon allows 500 characters,
	// and the same author's note is cleaned again for every post on a page, so this is far lower
	// than MastodonMaxHTML.
	MastodonMaxBio = 32 * 1024

	// MastodonMaxField is the most bytes kept from one value in an account's profile fields
	MastodonMaxField = 8 * 1024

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

	// Block elements that the policy removes.  Without a separator, the text of two neighbors runs together.
	blockTag = regexp.MustCompile(`(?i)<(/?)(div|section|article|aside|header|footer|nav|main|figure|figcaption|table|caption|thead|tbody|tfoot|tr|td|th|dl|dt|dd|form|fieldset|address|details|summary|center|hr|h[1-6])(?:[\s/](?:[^>"']|"[^"]*"|'[^']*')*)?>`)

	// Blurhash text is base 83, and a real one is between 6 and about 170 characters
	blurhashPattern = regexp.MustCompile(`^[0-9A-Za-z#$%*+,\-.:;=?@\[\]^_{|}~]{6,200}$`)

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

// articleBlockTag is blockTag for the long-form list.  That list keeps headings, figures, tables and rules
// as they are, so only the wrappers it removes need a separator.
var articleBlockTag = regexp.MustCompile(`(?i)<(/?)(div|section|article|aside|header|footer|nav|main|dl|dt|dd|form|fieldset|address|details|summary|center)(?:[\s/](?:[^>"']|"[^"]*"|'[^']*')*)?>`)

var (
	// An image must be an absolute https address, which also rules out data:, javascript:, blob: and //host forms
	articleImageSource = regexp.MustCompile(`(?i)^https://[^\s\x00-\x1f"'<>\\]{1,1000}$`)
	articleSize        = regexp.MustCompile(`^[0-9]{1,5}$`)
	imageTag           = regexp.MustCompile(`<img(\s[^>]*)?/?>`)
	imageSource        = regexp.MustCompile(` src="([^"]*)"`)
	imageAlt           = regexp.MustCompile(` alt="([^"]*)"`)

	articlePolicy = sync.OnceValue(newArticlePolicy)
)

// newArticlePolicy builds the allowlist for long-form content (an Article, which has headings, pictures
// and tables).  It keeps everything the Mastodon list keeps and adds the structure of a document.
// It still has no scripts, styles, frames, forms, SVG or MathML, no style attribute, and no class other
// than Mastodon's own.  Pictures load from absolute https addresses only, and finishArticleImages then applies the host and count
// limits and adds the lazy-loading and no-referrer attributes.
func newArticlePolicy() *bluemonday.Policy {

	policy := newMastodonPolicy()

	policy.AllowElements("h1", "h2", "h3", "h4", "h5", "h6", "hr", "sub", "sup", "mark", "figure", "figcaption")
	policy.AllowElements("table", "caption", "thead", "tbody", "tfoot", "tr", "th", "td")
	policy.AllowElements("img")

	policy.AllowAttrs("src").Matching(articleImageSource).OnElements("img")
	policy.AllowAttrs("alt", "title").OnElements("img")
	policy.AllowAttrs("width", "height").Matching(articleSize).OnElements("img")
	policy.AllowAttrs("colspan", "rowspan").Matching(mastodonDigits).OnElements("td", "th")

	return policy
}

// ArticleMaxImages is the most pictures kept in one long-form post.  Every picture is a request that the reader's
// device makes to a host the author chose, so a post cannot hold an unlimited number of them.
const ArticleMaxImages = 20

// finishArticleImages keeps the pictures that may load, and adds the attributes that keep them from tracking
// the reader: a picture loads lazily and sends no referrer.  A picture without an allowed source (see
// articleImageAllowed), and every picture past ArticleMaxImages, is removed and its alt text stays as text.
// The input is the policy's own output, where an attribute value cannot hold a ">" or a quote, so a tag can be
// matched on its own.
func finishArticleImages(value string) string {

	if !strings.Contains(value, "<img") {
		return value
	}

	kept := 0

	return imageTag.ReplaceAllStringFunc(value, func(tag string) string {

		source := imageSource.FindStringSubmatch(tag)

		if source == nil || kept >= ArticleMaxImages || !articleImageAllowed(html.UnescapeString(source[1])) {

			if alt := imageAlt.FindStringSubmatch(tag); alt != nil {
				return alt[1]
			}

			return ""
		}

		kept++
		return `<img loading="lazy" referrerpolicy="no-referrer"` + strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(tag, "<img"), ">"), "/") + ">"
	})
}

// articleImageAllowed returns TRUE when a reader's device may load a picture from this address.  The reader's
// browser makes the request, not this server.  An address is allowed when it is https, has no user name or
// password, and names a public host: not an IP address in any notation (a browser reads "2130706433", "0x7f.1"
// and "017.0.0.1" as IPv4 addresses), not a single-label name, and not a local name (see uri.IsLocalHostname).
//
// This only checks the name.  It cannot see where the name resolves, and the author chooses the name, so
// "evil.example.com" with an A record of 192.168.1.1 passes, as do "printer.lan", "router.home.arpa" and
// "nas.corp".  A client that must keep a post away from the reader's own network has to proxy the pictures or
// check the resolved address.
func articleImageAllowed(address string) bool {

	parsed, err := url.Parse(address)

	if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Opaque != "" {
		return false
	}

	host, err := idna.Lookup.ToASCII(strings.TrimSuffix(parsed.Hostname(), "."))

	if err != nil || host == "" || len(host) > 253 {
		return false
	}

	host = strings.ToLower(host)

	// Names are letters, digits and hyphens.  This rules out IPv6 literals (colons), percent escapes and spaces.
	for _, char := range host {
		if (char < 'a' || char > 'z') && (char < '0' || char > '9') && char != '-' && char != '.' {
			return false
		}
	}

	labels := strings.Split(host, ".")

	if len(labels) < 2 {
		return false
	}

	for _, label := range labels {
		if label == "" || len(label) > 63 {
			return false
		}
	}

	// A real top-level domain starts with a letter.  Any name that ends in a number is read as an IP address.
	if first := labels[len(labels)-1][0]; first < 'a' || first > 'z' {
		return false
	}

	return !uri.IsLocalHostname(host)
}

// MastodonArticleHTML cleans the content of a long-form post (an Article) from another server, or from a
// local author.  It keeps headings, figures, tables, rules and pictures that MastodonHTML turns into plain
// paragraphs, and it applies the same caps and the same hostile-input rules (see newArticlePolicy).
func MastodonArticleHTML(value string) string {
	return cleanMarkup(value, MastodonMaxHTML, articleRules)
}

// LongFormMark starts the content of a status that holds long-form markup.  toot's Status has no field to
// say so, so the builder of the status puts this mark in front of the content (MarkLongForm) and the cleaner
// of the response reads it (MastodonStatusHTML).  It is a private-use character, which no cleaner lets
// through, so it never reaches a client.  Every builder strips private-use characters from the content it
// reads (StripPrivateUse, MarkLongForm) before it decides to mark, so an author cannot type the mark.
const LongFormMark = "\uE002"

// MarkLongForm marks status content as long-form.  Empty content stays empty.
func MarkLongForm(value string) string {

	value = StripPrivateUse(value)

	if value == "" {
		return ""
	}

	return LongFormMark + value
}

// StripPrivateUse removes every private-use character (U+E000 to U+F8FF, which holds LongFormMark) from content
// from an author.  A builder runs this on content before it decides whether to mark it, so only the builder can
// ever put a mark in front of content.
func StripPrivateUse(value string) string {

	if !strings.ContainsFunc(value, isPrivateUse) {
		return value
	}

	return strings.Map(func(char rune) rune {
		if isPrivateUse(char) {
			return -1
		}
		return char
	}, value)
}

// MastodonStatusHTML cleans the content of a status: with the long-form list when the content is marked
// (see MarkLongForm), and with Mastodon's list otherwise.
func MastodonStatusHTML(value string) string {

	if rest, found := strings.CutPrefix(value, LongFormMark); found {
		return MastodonArticleHTML(rest)
	}

	return MastodonHTML(value)
}

// MastodonHTML cleans markup from another server so that it is safe to hand to a Mastodon client.
// It keeps the allowlist that Mastodon uses (paragraphs, line breaks, links, mentions and hashtags,
// basic formatting), turns headings into bold paragraphs as Mastodon does, and removes everything else, including scripts, styles, forms, frames, event
// attributes and unsafe URLs.  Input is capped at MastodonMaxHTML bytes and nesting at
// MastodonMaxDepth levels, so the work done for one value stays bounded.
func MastodonHTML(value string) string {
	return MastodonHTMLLimit(value, MastodonMaxHTML)
}

// MastodonHTMLLimit is MastodonHTML with a smaller cap on the input, for fields that Mastodon itself keeps short
func MastodonHTMLLimit(value string, limit int) string {
	return cleanMarkup(value, limit, strictMarkup)
}

// markupRules is everything that differs between the strict list (notes, bios, replies: what Mastodon keeps)
// and the long-form list (articles).  The cleaning steps are the same for both.
type markupRules struct {
	policy       func() *bluemonday.Policy
	blockTag     *regexp.Regexp // Block elements that this list removes, which need a separator
	flattenHeads bool           // TRUE to turn headings into bold paragraphs, as Mastodon does
	finish       func(string) string
}

var (
	strictMarkup = markupRules{policy: mastodonPolicy, blockTag: blockTag, flattenHeads: true}
	articleRules = markupRules{policy: articlePolicy, blockTag: articleBlockTag, finish: finishArticleImages}
)

func cleanMarkup(value string, limit int, rules markupRules) string {

	if value == "" {
		return ""
	}

	value = cleanRunes(truncate(value, min(limit, MastodonMaxHTML)))

	if rules.flattenHeads && (strings.Contains(value, "<h") || strings.Contains(value, "<H")) {
		value = headingClose.ReplaceAllString(headingOpen.ReplaceAllString(value, "<p><strong>"), "</strong></p>")
	}

	// The separators are marks until the policy has run, since a space or a <br> put in earlier could
	// be doubled or sit next to a real one.  cleanRunes has already dropped any mark typed into the input,
	// and a mark written as an entity (&#xE001;) is dropped here, so only the marks made below can exist.
	separated := false

	if strings.Contains(value, "<") {

		if rules.blockTag.MatchString(value) {
			separated = true
			value = rules.blockTag.ReplaceAllStringFunc(privateEntity.ReplaceAllStringFunc(value, dropPrivateEntity), blockSeparator)
		}
	}

	result := rules.policy().Sanitize(value)

	if markupDepth(result) > MastodonMaxDepth {
		result = "<p>" + textPolicy().Sanitize(value) + "</p>"
	}

	if rules.finish != nil {
		result = rules.finish(result)
	}

	if separated {
		result = trimBreaks(separatorRun.ReplaceAllStringFunc(encodedMark.ReplaceAllString(result, ""), resolveSeparator))
	}

	// Numeric entities (&#1;, &#x202e;) decode while the markup is parsed, so this must run after
	return cleanRunes(result)
}

// The marks that stand in for a removed block element until the policy has run: a space, and a line break
const (
	spaceMark = "\uE000"
	breakMark = "\uE001"
)

var (
	separatorRun = regexp.MustCompile(` *[` + spaceMark + breakMark + `][` + spaceMark + breakMark + ` ]*`)

	// privateEntity is a numeric character reference, which the HTML parser turns into a character
	privateEntity = regexp.MustCompile(`&#(?:[xX][0-9a-fA-F]+|[0-9]+);?`)

	// encodedMark is a mark that a block tag typed inside an attribute value left in a link, after the
	// policy percent-encoded it
	encodedMark = regexp.MustCompile(`(?i)%EE%80%8[01]`)
)

// dropPrivateEntity removes a numeric character reference that would become a private-use character
func dropPrivateEntity(reference string) string {

	digits := strings.TrimSuffix(reference[2:], ";")
	base := 10

	if digits[0] == 'x' || digits[0] == 'X' {
		digits, base = digits[1:], 16
	}

	if number, err := strconv.ParseUint(digits, base, 32); err == nil && number >= privateUseStart && number <= privateUseEnd {
		return ""
	}

	return reference
}

// isPrivateUse is TRUE for the private-use area of the basic plane, where the separator marks live.  Nothing a
// post needs is there (it holds icon fonts and the like), and removing it keeps the marks unforgeable.
func isPrivateUse(char rune) bool {
	return char >= privateUseStart && char <= privateUseEnd
}

const (
	privateUseStart = 0xE000
	privateUseEnd   = 0xF8FF
)

// blockSeparator returns the mark that stands in for a block element's tag when the element is removed.
// Text on each side of a closing tag is kept apart by a line break (a space for table cells), and an
// opening tag leaves a space, so "a<div>b</div>" does not read "ab".
func blockSeparator(tag string) string {

	name := strings.ToLower(strings.TrimLeft(tag, "</"))
	closing := strings.HasPrefix(tag, "</")

	switch {
	case !closing && !strings.HasPrefix(name, "hr"):
		return spaceMark
	case strings.HasPrefix(name, "td"), strings.HasPrefix(name, "th"):
		return spaceMark
	}

	return breakMark
}

// resolveSeparator turns a run of marks (and the spaces around them) into one line break when the run
// holds a break mark, and into one space otherwise
func resolveSeparator(run string) string {

	if strings.Contains(run, breakMark) {
		return "<br>"
	}

	return " "
}

// trimBreaks removes the line breaks and spaces that separators leave at either end of a value
func trimBreaks(value string) string {

	for {
		trimmed := strings.TrimSpace(value)
		trimmed = strings.TrimPrefix(trimmed, "<br>")
		trimmed = strings.TrimSuffix(trimmed, "<br>")

		if trimmed == value {
			return value
		}

		value = trimmed
	}
}

// MastodonText cleans a value that Mastodon treats as plain text (display names, content warnings,
// alt text, poll options, and so on).  Control and bidirectional override characters are dropped
// and the length is capped.  The value is not parsed as markup and not escaped: it is text, so
// "a<b" and "AT&copy" keep their characters, and the client escapes what it shows, as Mastodon's
// own clients do.
func MastodonText(value string) string {
	return cleanRunes(truncate(value, MastodonMaxText))
}

// MastodonString cleans a string of unknown kind with the rules of MastodonText and a larger cap.
// It is for values that are written to the API without a field of their own here.
func MastodonString(value string) string {
	return cleanRunes(truncate(value, MastodonMaxHTML))
}

// MastodonBlurhash returns the value if it can be a blurhash, and an empty string for anything else
func MastodonBlurhash(value string) string {

	if blurhashPattern.MatchString(value) {
		return value
	}

	return ""
}

// MastodonURL returns the value if it is an absolute web address, and an empty string for anything else.
// It needs the scheme http or https and a host, and it has no user name or password.  A scheme such
// as javascript: or data: is never passed along.
func MastodonURL(value string) string {

	if value == "" {
		return ""
	}

	if len(value) > 2048 || strings.ContainsFunc(value, isUnsafeURLRune) {
		return ""
	}

	parsed, err := url.Parse(value)

	if err != nil {
		return ""
	}

	switch strings.ToLower(parsed.Scheme) {
	case "http", "https":
		if parsed.Hostname() != "" && parsed.User == nil {
			return value
		}
	}

	return ""
}

// isUnsafeURLRune is TRUE for characters that never belong in a web address: controls and bidi marks
func isUnsafeURLRune(char rune) bool {
	return unicode.IsControl(char) || isBidi(char) || char == 0xFEFF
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

// isStripped returns TRUE for characters that no post needs: C0 and C1 controls, bidi overrides, the
// private-use area, and the byte-order and non-character code points.
func isStripped(char rune) bool {

	if char == '\n' || char == '\t' || char == '\r' {
		return false
	}

	return unicode.IsControl(char) || isBidi(char) || isPrivateUse(char) || char == 0xFFFE || char == 0xFFFF || char == 0xFEFF
}

// isBidi is TRUE for the characters that reorder the text around them: the embeddings and overrides
// (U+202A to U+202E) and the isolates (U+2066 to U+2069).  They can make "evil.exe" read as
// "exe.live" in a name or a link.  The joiners (ZWJ, ZWNJ) and variation selectors are not here, so
// emoji sequences and Persian and Indic names stay whole.
func isBidi(char rune) bool {
	return (char >= 0x202A && char <= 0x202E) || (char >= 0x2066 && char <= 0x2069)
}

// markupDepth returns the deepest element nesting in markup that the policy has already cleaned.
// It follows the way a browser builds the tree: a closing tag closes the nearest open element of the
// same name and is ignored when there is none, so a run of stray closing tags cannot hide the
// nesting that follows them.  It stops counting as soon as the limit is passed.
func markupDepth(markup string) int {

	tokens := html.NewTokenizer(strings.NewReader(markup))
	open := make([]string, 0, MastodonMaxDepth+1)
	deepest := 0

	for {
		switch tokens.Next() {

		case html.ErrorToken:
			return deepest

		case html.StartTagToken:
			name, _ := tokens.TagName()

			// A void element has no end tag and holds nothing, so it cannot nest
			if string(name) == "br" || string(name) == "img" || string(name) == "hr" {
				continue
			}

			open = append(open, string(name))

			deepest = max(deepest, len(open))

			if deepest > MastodonMaxDepth {
				return deepest
			}

		case html.EndTagToken:
			name, _ := tokens.TagName()

			for index := len(open) - 1; index >= 0; index-- {
				if open[index] == string(name) {
					open = open[:index]
					break
				}
			}
		}
	}
}
