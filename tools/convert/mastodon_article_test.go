package convert

import (
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"golang.org/x/net/html"
)

// editorJSArticle is the HTML that Emissary publishes for a Visual Editor article: goeditorjs and the
// blocks in tools/editorjs-blocks write it, and tools/markdown sanitizes it (see service.Content.Format).
const editorJSArticle = `<h2>Why we moved</h2>` +
	`<p style="text-align: center">It was <b>time</b> &amp; we <a href="https://example.com/post">said so</a>.</p>` +
	`<img src="https://cdn.example.com/photo.jpg" alt="A harbor at dawn" class="stretched">` +
	`<ul><li>one</li><li>two</li></ul>` +
	`<blockquote style="text-align: left">Quoted.</blockquote>` +
	`<pre><code class="language-go">fmt.Println("hi")</code></pre>` +
	`<table><tbody><tr><td>a</td><td>b</td></tr></tbody></table>` +
	`<hr>` +
	`<h3>Next</h3><p>Done.</p>`

// requireNoEventAttributes reads the markup the way a browser would, so text that only looks like an attribute
// (inside another attribute's value) is not mistaken for one.
func requireNoEventAttributes(t *testing.T, markup string) {

	tokens := html.NewTokenizer(strings.NewReader(markup))

	for tokens.Next() != html.ErrorToken {
		token := tokens.Token()

		for _, attribute := range token.Attr {
			require.False(t, strings.HasPrefix(strings.ToLower(attribute.Key), "on"), "event attribute %q in %s", attribute.Key, markup)
			require.NotEqual(t, "style", strings.ToLower(attribute.Key), markup)
		}
	}
}

func TestMastodonArticleHTML_KeepsLongFormMarkup(t *testing.T) {

	result := MastodonArticleHTML(editorJSArticle)

	require.Equal(t, `<h2>Why we moved</h2>`+
		`<p>It was <b>time</b> &amp; we <a href="https://example.com/post" rel="nofollow noreferrer noopener" target="_blank">said so</a>.</p>`+
		`<img loading="lazy" referrerpolicy="no-referrer" src="https://cdn.example.com/photo.jpg" alt="A harbor at dawn">`+
		`<ul><li>one</li><li>two</li></ul>`+
		`<blockquote>Quoted.</blockquote>`+
		`<pre><code>fmt.Println(&#34;hi&#34;)</code></pre>`+
		`<table><tbody><tr><td>a</td><td>b</td></tr></tbody></table>`+
		`<hr>`+
		`<h3>Next</h3><p>Done.</p>`, result)

	t.Run("Mastodon's list flattens the same article", func(t *testing.T) {
		strict := MastodonHTML(editorJSArticle)
		require.NotContains(t, strict, "<h2")
		require.NotContains(t, strict, "<img")
		require.NotContains(t, strict, "<table")
		require.NotContains(t, strict, "<hr")
	})
}

func TestMastodonArticleHTML_FigureAndTable(t *testing.T) {

	input := `<figure><img src="https://e.example/a.png" alt="a" width="640" height="480"><figcaption>Caption</figcaption></figure>` +
		`<table><caption>T</caption><thead><tr><th colspan="2">h</th></tr></thead><tbody><tr><td rowspan="2">x</td><td>y</td></tr></tbody><tfoot><tr><td>f</td></tr></tfoot></table>` +
		`<h1>1</h1><h4>4</h4><h6>6</h6><sub>s</sub><sup>p</sup>`

	result := MastodonArticleHTML(input)

	for _, want := range []string{"<figure>", "<figcaption>Caption</figcaption>", `width="640"`, `height="480"`, "<caption>T</caption>", "<thead>", "<tfoot>", `colspan="2"`, `rowspan="2"`, "<h1>1</h1>", "<h4>4</h4>", "<h6>6</h6>", "<sub>s</sub>", "<sup>p</sup>"} {
		require.Contains(t, result, want)
	}
}

func TestMastodonArticleHTML_Images(t *testing.T) {

	t.Run("every image loads lazily and sends no referrer", func(t *testing.T) {
		result := MastodonArticleHTML(`<img src="https://a.example/1.png"><img src="HTTPS://a.example/2.png">`)
		require.Equal(t, 2, strings.Count(result, `<img loading="lazy" referrerpolicy="no-referrer" src="`), result)
	})

	t.Run("an image cannot choose its own loading or referrer policy", func(t *testing.T) {
		result := MastodonArticleHTML(`<img loading="eager" referrerpolicy="unsafe-url" src="https://a.example/1.png">`)
		require.Equal(t, `<img loading="lazy" referrerpolicy="no-referrer" src="https://a.example/1.png">`, result)
	})

	rejected := map[string]string{
		"data svg":            `<img src="data:image/svg+xml;base64,PHN2ZyBvbmxvYWQ9YWxlcnQoMSk+">`,
		"data svg, plain":     `<img src="data:image/svg+xml,<svg onload=alert(1)>">`,
		"data png":            `<img src="data:image/png;base64,iVBORw0KGgo=">`,
		"javascript":          `<img src="javascript:alert(1)">`,
		"mixed case":          `<img src="JaVaScRiPt:alert(1)">`,
		"entity scheme":       `<img src="&#106;avascript:alert(1)">`,
		"tabbed scheme":       "<img src=\"java\tscript:alert(1)\">",
		"vbscript":            `<img src="vbscript:msgbox(1)">`,
		"protocol relative":   `<img src="//evil.example/x.png">`,
		"relative":            `<img src="/x.png">`,
		"mailto":              `<img src="mailto:a@b.example">`,
		"file":                `<img src="file:///etc/passwd">`,
		"ftp":                 `<img src="ftp://evil.example/x.png">`,
		"blob":                `<img src="blob:https://evil.example/uuid">`,
		"no source":           `<img alt="nothing">`,
		"empty source":        `<img src="">`,
		"quote breakout":      `<img src="https://a.example/x.png&quot; onerror=&quot;alert(1)">`,
		"space in the source": `<img src="https://a.example/x.png onerror=alert(1)">`,
		"too long":            `<img src="https://a.example/` + strings.Repeat("a", 2000) + `">`,
		"backslash":           `<img src="https://a.example\@evil.example/x.png">`,
	}

	for name, input := range rejected {
		t.Run("rejects "+name, func(t *testing.T) {
			result := MastodonArticleHTML(input)
			require.NotContains(t, result, "<img", result)
			require.NotContains(t, strings.ToLower(result), "alert", result)
			require.NotContains(t, strings.ToLower(result), "javascript", result)
		})
	}

	t.Run("strips what an image may not carry", func(t *testing.T) {
		result := MastodonArticleHTML(`<img src="https://a.example/1.png" srcset="https://evil.example/2x.png 2x" sizes="100vw" onerror="alert(1)" onload="alert(2)" style="width:100vw" class="mention" id="x" usemap="#m" ismap crossorigin="use-credentials" ping="https://evil.example" data-x="1" width="10px" height="auto">`)
		require.Equal(t, `<img loading="lazy" referrerpolicy="no-referrer" src="https://a.example/1.png">`, result)
	})

	t.Run("width and height are plain numbers", func(t *testing.T) {
		require.Contains(t, MastodonArticleHTML(`<img src="https://a.example/1.png" width="300" height="200">`), `width="300" height="200"`)

		for _, size := range []string{"100%", "1e9", "-5", "10px", "calc(1px)", "1;display:none", "123456", ""} {
			result := MastodonArticleHTML(`<img src="https://a.example/1.png" width="` + size + `" height="` + size + `">`)
			require.NotContains(t, result, "width", size)
			require.NotContains(t, result, "height", size)
		}
	})

	t.Run("an image tag typed in text is text", func(t *testing.T) {
		result := MastodonArticleHTML(`&lt;img src=x onerror=alert(1)&gt;`)
		require.NotContains(t, result, "<img")
	})
}

// Everything the strict list refuses, except the pictures that the article list keeps on purpose
func TestMastodonArticleHTML_RemovesHostileMarkup(t *testing.T) {

	for name, test := range hostile {

		if name == "image" {
			continue
		}

		t.Run(name, func(t *testing.T) {
			result := MastodonArticleHTML(test.input)
			require.NotContains(t, strings.ToLower(result), strings.ToLower(test.banned), result)
			require.NotContains(t, result, "<script")
			require.NotContains(t, result, "<svg")
			require.NotContains(t, result, "<img")
		})
	}
}

func TestMastodonArticleHTML_HostileLongFormInputs(t *testing.T) {

	tests := map[string]struct{ input, banned string }{
		"mXSS form and math":          {`<form><math><mtext></form><form><mglyph><style></math><img src onerror=alert(1)>`, "alert"},
		"mXSS svg style":              {`<svg></p><style><a id="</style><img src=1 onerror=alert(1)>">`, "alert"},
		"mXSS noscript":               {`<noscript><p title="</noscript><img src=x onerror=alert(1)>">`, "alert"},
		"mXSS table foster":           {`<table><tr><td><svg><style><img src=x onerror=alert(1)></style></svg></td></tr></table>`, "alert"},
		"mXSS select":                 {`<select><template><style><img src=x onerror=alert(1)></style></template></select>`, "alert"},
		"mXSS textarea":               {`<textarea></textarea><img src=x onerror=alert(1)>`, "alert"},
		"mXSS listing":                {`<listing>&lt;img src=x onerror=alert(1)&gt;</listing>`, "<img "},
		"mXSS xmp":                    {`<xmp><p title="</xmp><img src=x onerror=alert(1)>"></xmp>`, "alert"},
		"mXSS title":                  {`<title><a title="</title><img src=x onerror=alert(1)>"></title>`, "alert"},
		"svg inside figure":           {`<figure><svg onload=alert(1)></svg></figure>`, "alert"},
		"svg image href":              {`<svg><image href="javascript:alert(1)"></svg>`, "alert"},
		"svg use":                     {`<svg><use href="data:image/svg+xml,<svg id='x' onload='alert(1)'/>#x"></svg>`, "alert"},
		"math href":                   {`<math href="javascript:alert(1)">x</math>`, "javascript"},
		"link href javascript":        {`<a href="javascript:alert(1)">x</a>`, "javascript"},
		"link href with spaces":       {`<a href=" javascript:alert(1)">x</a>`, "javascript"},
		"link href with newline":      {"<a href=\"jav\nascript:alert(1)\">x</a>", "alert"},
		"link href entity colon":      {`<a href="javascript&colon;alert(1)">x</a>`, "alert"},
		"link href entity tab":        {`<a href="javascript&Tab;:alert(1)">x</a>`, "alert"},
		"link href hex entity":        {`<a href="&#x6A;avascript:alert(1)">x</a>`, "alert"},
		"link data html":              {`<a href="data:text/html,<script>alert(1)</script>">x</a>`, "alert"},
		"css expression":              {`<p style="width:expression(alert(1))">x</p>`, "expression"},
		"css import":                  {`<style>@import 'https://evil.example/x.css';</style>x`, "evil"},
		"css url in a table":          {`<table style="background:url(https://evil.example/x)"><tr><td style="background:url(javascript:alert(1))">x</td></tr></table>`, "evil"},
		"style on a heading":          {`<h1 style="position:fixed;top:0;left:0;width:100vw;height:100vh">x</h1>`, "position"},
		"event on a heading":          {`<h2 onclick="alert(1)" onmouseover="alert(2)">x</h2>`, "alert"},
		"event on a figure":           {`<figure onpointerenter="alert(1)"><figcaption onclick="alert(2)">x</figcaption></figure>`, "alert"},
		"event on a table cell":       {`<table><tr><td onmouseover="alert(1)" colspan="2" onclick="alert(2)">x</td></tr></table>`, "alert"},
		"class on a heading":          {`<h2 class="fixed inset-0 z-50 mention">x</h2>`, "inset-0"},
		"class on an image":           {`<img src="https://a.example/x.png" class="fixed inset-0">`, "inset-0"},
		"id and name":                 {`<h2 id="user-content-x" name="cookie">x</h2>`, "id="},
		"id on an image":              {`<img src="https://a.example/x.png" id="x" name="y">`, "id="},
		"iframe in a figure":          {`<figure><iframe src="https://evil.example/embed"></iframe></figure>`, "iframe"},
		"video autoplay":              {`<video src="https://evil.example/v.mp4" autoplay onerror="alert(1)"></video>`, "video"},
		"audio":                       {`<audio src="https://evil.example/a.mp3" autoplay></audio>`, "audio"},
		"source and picture":          {`<picture><source srcset="https://evil.example/a.png"><img src="https://a.example/x.png"></picture>`, "evil"},
		"object data":                 {`<object data="https://evil.example/x.swf"></object>`, "object"},
		"embed":                       {`<embed src="https://evil.example/x.swf">`, "embed"},
		"form and input":              {`<form action="https://evil.example"><input name="password" type="password"><button>go</button></form>`, "input"},
		"form action on a button":     {`<button formaction="https://evil.example">x</button>`, "evil"},
		"base":                        {`<base href="https://evil.example/"><img src="/x.png">`, "evil"},
		"meta":                        {`<meta http-equiv="refresh" content="0;url=https://evil.example">`, "evil"},
		"link element":                {`<link rel="stylesheet" href="https://evil.example/x.css">`, "stylesheet"},
		"script in a table":           {`<table><tr><td><script>alert(1)</script></td></tr></table>`, "alert"},
		"script in a heading":         {`<h1><script>alert(1)</script></h1>`, "alert"},
		"script with a src":           {`<script src="https://evil.example/x.js"></script>`, "evil"},
		"unclosed attribute":          {`<img src="https://a.example/x.png" alt="<script>alert(1)</script>`, "<script"},
		"alt with markup":             {`<img src="https://a.example/x.png" alt="x&quot;><script>alert(1)</script>">`, "<script"},
		"title with markup":           {`<img src="https://a.example/x.png" title="&quot; onerror=&quot;alert(1)">`, "\" onerror"},
		"link target":                 {`<a href="https://example.com" target="_top" ping="https://evil.example">x</a>`, "evil"},
		"null bytes":                  {"<h2>x</h2><scr\x00ipt>alert(1)</scr\x00ipt>", "<script"},
		"null byte in a src":          {"<img src=\"https://a.example/x.png\x00onerror=alert(1)\">", " onerror"},
		"comment hides a tag":         {`<!--><img src=x onerror=alert(1)>-->`, "alert"},
		"conditional comment":         {`<!--[if IE]><img src=x onerror=alert(1)><![endif]-->`, "alert"},
		"xml processing instruction":  {`<?xml version="1.0"?><img src=x onerror=alert(1)>`, "alert"},
		"doctype":                     {`<!DOCTYPE html><h2>x</h2><img src=x onerror=alert(1)>`, "alert"},
		"template":                    {`<template><script>alert(1)</script></template>`, "alert"},
		"double encoded entity":       {`<p>&amp;lt;script&amp;gt;alert(1)&amp;lt;/script&amp;gt;</p>`, "<script"},
		"entity decoded tag":          {`&lt;img src=x onerror=alert(1)&gt;`, "<img "},
		"bidi override in a heading":  {"<h2>\u202Eexe.txt</h2>", "\u202e"},
		"private use character typed": {"<h2>a\uE002b</h2>", "\uE002"},
	}

	for name, test := range tests {
		t.Run(name, func(t *testing.T) {
			result := MastodonArticleHTML(test.input)
			require.NotContains(t, strings.ToLower(result), strings.ToLower(test.banned), result)
			require.NotContains(t, result, "<script")
			require.NotContains(t, result, "<svg")
			require.NotContains(t, result, "<iframe")
			require.NotContains(t, result, "<style")
			require.NotContains(t, result, "<form")
			require.NotContains(t, result, " style=")
			requireNoEventAttributes(t, result)
			require.NotContains(t, result, "javascript:")
			require.NotContains(t, result, "\uE000")
			require.NotContains(t, result, "\uE001")
			require.NotContains(t, result, "\uE002")
		})
	}
}

// The only attributes an article keeps are the ones listed here, and the only classes are Mastodon's own
func TestMastodonArticleHTML_AttributesAreAllowlisted(t *testing.T) {

	attribute := regexp.MustCompile(`<[a-z0-9]+|\s([a-z-]+)=`)

	result := MastodonArticleHTML(editorJSArticle +
		`<p class="mention hashtag" style="x" id="y" data-a="b" title="t" lang="en" dir="rtl" hidden onclick="x">a</p>` +
		`<span class="mention" translate="no" style="x">b</span>` +
		`<a class="mention" href="https://example.com/" id="x" download="x" target="_top" ping="x">c</a>` +
		`<h2 class="mention" id="x" align="center">d</h2><table border="1" cellpadding="9" width="500" class="x"><tr><td width="9" style="x" bgcolor="red" class="mention">e</td></tr></table>`)

	allowed := map[string]bool{
		"loading": true, "referrerpolicy": true, "src": true, "alt": true, "width": true, "height": true,
		"href": true, "rel": true, "target": true, "class": true, "translate": true, "colspan": true, "rowspan": true,
	}

	for _, match := range attribute.FindAllStringSubmatch(result, -1) {
		if match[1] == "" {
			continue
		}

		require.True(t, allowed[match[1]], "attribute %q was kept in %s", match[1], result)
	}

	require.Contains(t, result, `class="mention"`)
	require.NotContains(t, result, "<h2 ")
	require.NotContains(t, result, "<table ")
	require.NotContains(t, result, "<td ")
}

func TestMastodonArticleHTML_Links(t *testing.T) {

	for input, want := range map[string]string{
		`<a href="https://example.com/a">x</a>`:        `<a href="https://example.com/a" rel="nofollow noreferrer noopener" target="_blank">x</a>`,
		`<a href="mailto:a@example.com">x</a>`:         `<a href="mailto:a@example.com" rel="nofollow noreferrer">x</a>`,
		`<a href="/relative">x</a>`:                    `x`,
		`<a href="ftp://example.com/">x</a>`:           `x`,
		`<a href="//example.com/">x</a>`:               `x`,
		`<a href="javascript:alert(1)">x</a>`:          `x`,
		`<a href="data:text/html,hi">x</a>`:            `x`,
		`<a href="https://example.com" rel="me">x</a>`: `<a href="https://example.com" rel="me nofollow noreferrer noopener" target="_blank">x</a>`,
	} {
		require.Equal(t, want, MastodonArticleHTML(input), input)
	}
}

// Block structure is not flattened: headings and paragraphs keep their tags and their order
func TestMastodonArticleHTML_KeepsBlockStructure(t *testing.T) {

	require.Equal(t, `<h2>A</h2><p>b</p><h3>C</h3><p>d</p>`, MastodonArticleHTML(`<h2>A</h2><p>b</p><h3>C</h3><p>d</p>`))
	require.Equal(t, `<p>a</p><p>b</p>`, MastodonArticleHTML(`<p>a</p><p>b</p>`))
	require.Equal(t, `a<hr>b`, MastodonArticleHTML(`a<hr>b`))
	require.Equal(t, `<h1>x</h1>`, MastodonArticleHTML(`<H1 CLASS="x" onclick="y">x</H1>`))

	t.Run("an uppercase image tag is kept", func(t *testing.T) {
		require.Equal(t, `<img loading="lazy" referrerpolicy="no-referrer" src="https://a.example/x.png">`, MastodonArticleHTML(`<IMG SRC="https://a.example/x.png">`))
	})
}

// The wrappers the article list removes still leave a break, so the text on either side does not run together
func TestMastodonArticleHTML_RemovedWrappersKeepTextApart(t *testing.T) {

	require.Equal(t, `a<br>b`, MastodonArticleHTML(`<div>a</div><div>b</div>`))
	require.Equal(t, `a b`, MastodonArticleHTML(`a<div>b</div>`))
	require.Equal(t, `s<br>t`, MastodonArticleHTML(`<section>s</section><section>t</section>`))
	require.Equal(t, `<p>x</p>`, MastodonArticleHTML(`<div><p>x</p></div>`))
	require.Equal(t, `<h2>h</h2><p>x</p>`, MastodonArticleHTML(`<article><h2>h</h2><p>x</p></article>`), "a wrapper adds no break at the ends")
	require.Equal(t, `term<br>meaning`, MastodonArticleHTML(`<dl><dt>term</dt><dd>meaning</dd></dl>`))

	t.Run("a forged mark makes no break", func(t *testing.T) {
		require.Equal(t, "xy z", MastodonArticleHTML("x\uE001y<div>z</div>"))
		require.Equal(t, "<p>ab</p> c", MastodonArticleHTML("<p>a&#xE001;b</p><div>c</div>"))
		require.Equal(t, "<p>ab</p>", MastodonArticleHTML("<p>a&#xE001;b</p>"))
	})

	t.Run("a block tag typed in a link leaves no mark in it", func(t *testing.T) {
		for _, input := range []string{`<a href="http://a/<div>x">y</a>`, `<a href="http://a/</div>x">y</a>`} {
			result := MastodonArticleHTML(input)
			require.NotContains(t, strings.ToLower(result), "%ee%80", input)
		}
	})
}

func TestMastodonArticleHTML_Bounds(t *testing.T) {

	t.Run("huge input is cut off", func(t *testing.T) {
		result := MastodonArticleHTML("<h2>" + strings.Repeat("a", 10*MastodonMaxHTML) + "</h2>")
		require.LessOrEqual(t, len(result), MastodonMaxHTML+64)
	})

	t.Run("a cut never splits a character", func(t *testing.T) {
		result := MastodonArticleHTML(strings.Repeat("é", MastodonMaxHTML))
		require.True(t, strings.ToValidUTF8(result, "") == result)
	})

	t.Run("deep nesting is flattened to text", func(t *testing.T) {
		input := strings.Repeat("<blockquote>", 50000) + "deep" + strings.Repeat("</blockquote>", 50000)
		result := MastodonArticleHTML(input)
		require.LessOrEqual(t, markupDepth(result), 1)
		require.Contains(t, result, "<p>")
	})

	t.Run("deep nesting of tables and lists is flattened", func(t *testing.T) {
		input := strings.Repeat("<table><tr><td>", 5000) + "deep" + strings.Repeat("</td></tr></table>", 5000)
		result := MastodonArticleHTML(input)
		require.LessOrEqual(t, markupDepth(result), MastodonMaxDepth)
		require.NotContains(t, result, "<table")
	})

	t.Run("nesting at the limit is kept", func(t *testing.T) {
		input := strings.Repeat("<blockquote>", MastodonMaxDepth) + "<h2>ok</h2>" + strings.Repeat("</blockquote>", MastodonMaxDepth-1)
		require.LessOrEqual(t, markupDepth(input), MastodonMaxDepth+1)

		input = strings.Repeat("<blockquote>", MastodonMaxDepth-1) + "<h2>ok</h2>" + strings.Repeat("</blockquote>", MastodonMaxDepth-1)
		require.Equal(t, input, MastodonArticleHTML(input))
	})

	t.Run("stray closing tags do not hide the nesting after them", func(t *testing.T) {
		result := MastodonArticleHTML(strings.Repeat("</b>", 5000) + strings.Repeat("<h2>", 5000) + "x")
		require.LessOrEqual(t, markupDepth(result), MastodonMaxDepth)
	})

	t.Run("many images stay bounded", func(t *testing.T) {
		result := MastodonArticleHTML(strings.Repeat(`<img src="https://a.example/x.png">`, 20000))
		require.LessOrEqual(t, len(result), MastodonMaxHTML*2)
	})

	t.Run("invalid UTF-8 and control characters", func(t *testing.T) {
		require.Equal(t, "<h2>ab</h2>", MastodonArticleHTML("<h2>a\x00\x1b\x7f\xffb</h2>"))
	})

	t.Run("empty", func(t *testing.T) {
		require.Equal(t, "", MastodonArticleHTML(""))
	})
}

func TestMastodonStatusHTML(t *testing.T) {

	article := "<h2>Title</h2><p>body</p>"

	t.Run("marked content uses the article list, and the mark never leaves", func(t *testing.T) {
		result := MastodonStatusHTML(MarkLongForm(article))
		require.Equal(t, article, result)
	})

	t.Run("unmarked content uses Mastodon's list", func(t *testing.T) {
		require.Equal(t, "<p><strong>Title</strong></p><p>body</p>", MastodonStatusHTML(article))
		require.NotContains(t, MastodonStatusHTML(`<p>x</p><img src="https://a.example/x.png">`), "<img")
	})

	t.Run("a mark that is not first has no effect", func(t *testing.T) {
		result := MastodonStatusHTML("<p>x</p>" + LongFormMark + "<h2>y</h2>")
		require.NotContains(t, result, "<h2")
		require.NotContains(t, result, LongFormMark)
	})

	t.Run("a marked status is still cleaned", func(t *testing.T) {
		result := MastodonStatusHTML(MarkLongForm(`<h2 onclick="alert(1)">x</h2><script>alert(2)</script><img src="javascript:alert(3)">`))
		require.Equal(t, "<h2>x</h2>", result)
	})

	t.Run("a doubled mark is removed", func(t *testing.T) {
		require.Equal(t, "<h2>x</h2>", MastodonStatusHTML(MarkLongForm(LongFormMark+"<h2>x</h2>")))
	})

	t.Run("empty content stays empty and unmarked", func(t *testing.T) {
		require.Equal(t, "", MarkLongForm(""))
		require.Equal(t, "", MastodonStatusHTML(""))
		require.Equal(t, "", MastodonStatusHTML(LongFormMark))
	})

	t.Run("the other markup fields never honor the mark", func(t *testing.T) {
		require.NotContains(t, MastodonHTML(MarkLongForm(article)), "<h2")
		require.NotContains(t, MastodonHTMLLimit(MarkLongForm(article), MastodonMaxBio), "<h2")
		require.NotContains(t, MastodonHTML(MarkLongForm(article)), LongFormMark)
	})
}

// A reader's device loads these pictures, so literal addresses and well-known local names never reach it.
// A name that merely resolves to a private address is not caught here (see articleImageAllowed).
func TestMastodonArticleHTML_ImageAddressPolicy(t *testing.T) {

	allowed := []string{
		"https://cdn.example.com/a.png",
		"https://cdn.example.com:8443/a.png?size=2&x=1",
		"https://CDN.Example.COM./a.png",      // a trailing dot is the same public host
		"https://xn--bcher-kva.example/a.png", // punycode
		"https://bücher.example/a.png",        // the same name, written as Unicode
		"https://a-b.example.co.uk/x/y.jpg",
		"https://1password.example/logo.png", // a first label that starts with a digit is a name
	}

	for _, address := range allowed {
		t.Run("allows "+address, func(t *testing.T) {
			result := MastodonArticleHTML(`<img src="` + address + `">`)
			require.Contains(t, result, "<img ", result)
		})
	}

	refused := []string{
		// the scheme
		"http://cdn.example.com/a.png",
		"HTTP://cdn.example.com/a.png",
		// user names and passwords
		"https://user:pw@cdn.example.com/a.png",
		"https://user@cdn.example.com/a.png",
		"https://cdn.example.com@evil.example/a.png",
		"https://:@cdn.example.com/a.png",
		// loopback, private, link-local and unspecified IPv4
		"https://127.0.0.1/a.png",
		"https://127.1/a.png",
		"https://10.0.0.5/a.png",
		"https://172.16.0.1/a.png",
		"https://192.168.1.1/a.png",
		"https://169.254.169.254/latest/meta-data/",
		"https://100.64.0.1/a.png",
		"https://0.0.0.0/a.png",
		"https://0/a.png",
		"https://255.255.255.255/a.png",
		// public IPv4 is refused too: only names are allowed
		"https://93.184.216.34/a.png",
		// IPv6, with and without brackets and ports
		"https://[::1]/a.png",
		"https://[::1]:8443/a.png",
		"https://[::]/a.png",
		"https://[fe80::1]/a.png",
		"https://[fc00::1]/a.png",
		"https://[fd12:3456::1]/a.png",
		"https://[::ffff:127.0.0.1]/a.png",
		"https://[::ffff:7f00:1]/a.png",
		"https://[2001:db8::1]/a.png",
		"https://[2606:2800:220:1:248:1893:25c8:1946]/a.png",
		"https://::1/a.png",
		// numbers a browser reads as IPv4: decimal, hex, octal, mixed and short forms
		"https://2130706433/a.png",
		"https://3232235777/a.png",
		"https://0x7f000001/a.png",
		"https://0x7f.0.0.1/a.png",
		"https://0X7F.1/a.png",
		"https://017700000001/a.png",
		"https://0177.0.0.1/a.png",
		"https://0177.0000.0000.0001/a.png",
		"https://127.0.0.1./a.png",
		"https://169.254.43518/a.png",
		"https://0xa9.0xfe.0xa9.0xfe/a.png",
		"https://example.0x7f/a.png",
		"https://example.1/a.png",
		"https://example.com.1/a.png",
		// local and internal names
		"https://localhost/a.png",
		"https://localhost./a.png",
		"https://LOCALHOST/a.png",
		"https://app.localhost/a.png",
		"https://printer.local/a.png",
		"https://printer.local./a.png",
		"https://db.internal/a.png",
		"https://host.docker.internal/a.png",
		"https://router/a.png",
		"https://intranet/a.png",
		// shapes that are not names
		"https:///a.png",
		"https://./a.png",
		"https://.example.com/a.png",
		"https://exa mple.com/a.png",
		"https://example.com%2f@evil.example/a.png",
		"https://%31%32%37.0.0.1/a.png",
		"https://exa_mple.com/a.png",
		"https://" + strings.Repeat("a", 64) + ".example/a.png",
	}

	for _, address := range refused {
		t.Run("refuses "+address, func(t *testing.T) {
			require.False(t, articleImageAllowed(address), address)
			require.NotContains(t, MastodonArticleHTML(`<img src="`+address+`">`), "<img", address)
		})
	}
}

// A refused picture leaves its alt text behind, as text and not as markup
func TestMastodonArticleHTML_RefusedImageKeepsAltText(t *testing.T) {

	result := MastodonArticleHTML(`<p>See <img src="http://169.254.169.254/x.png" alt="a harbor at dawn"> here</p>`)
	require.Equal(t, `<p>See a harbor at dawn here</p>`, result)

	result = MastodonArticleHTML(`<p><img src="https://127.0.0.1/x.png" alt="&lt;script&gt;alert(1)&lt;/script&gt;"></p>`)
	require.NotContains(t, result, "<script")
	require.NotContains(t, result, "<img")
}

// One post cannot send a reader's device to an unlimited number of pictures
func TestMastodonArticleHTML_ImageCount(t *testing.T) {

	build := func(count int) string {
		var builder strings.Builder

		for index := 0; index < count; index++ {
			builder.WriteString(`<img src="https://cdn.example.com/` + strings.Repeat("x", index%3) + `.png" alt="pic` + string(rune('a'+index%26)) + `">`)
		}

		return builder.String()
	}

	t.Run("keeps the first twenty", func(t *testing.T) {
		result := MastodonArticleHTML(build(ArticleMaxImages))
		require.Equal(t, ArticleMaxImages, strings.Count(result, "<img "), result)
	})

	t.Run("removes the rest and keeps their alt text", func(t *testing.T) {
		result := MastodonArticleHTML(build(ArticleMaxImages + 5))
		require.Equal(t, ArticleMaxImages, strings.Count(result, "<img "), result)
		require.True(t, strings.HasSuffix(result, "picupicvpicwpicxpicy"), result)
	})

	t.Run("refused pictures do not use up the count", func(t *testing.T) {
		result := MastodonArticleHTML(strings.Repeat(`<img src="http://a.example/x.png">`, 50) + build(ArticleMaxImages))
		require.Equal(t, ArticleMaxImages, strings.Count(result, "<img "), result)
	})

	t.Run("many pictures and rules do not count as nesting", func(t *testing.T) {
		result := MastodonArticleHTML("<p>x</p>" + strings.Repeat(`<hr>`, 100) + build(ArticleMaxImages))
		require.Equal(t, ArticleMaxImages, strings.Count(result, "<img "), result)
		require.Equal(t, 100, strings.Count(result, "<hr"), result)
	})

	t.Run("thousands of pictures are cut to the limit", func(t *testing.T) {
		result := MastodonArticleHTML(strings.Repeat(`<img src="https://cdn.example.com/x.png">`, 5000))
		require.Equal(t, ArticleMaxImages, strings.Count(result, "<img "))
	})
}

// Private-use characters never survive StripPrivateUse, and a marked value is only marked once
func TestMarkLongForm_StripsForgedMarks(t *testing.T) {

	require.Equal(t, "<p>a</p>", StripPrivateUse("\uE002<p>\uE000a\uE001</p>\uF8FF"))
	require.Equal(t, "plain \U0001F600 text\u00e9", StripPrivateUse("plain \U0001F600 text\u00e9"))
	require.Equal(t, "\uF900", StripPrivateUse("\uF900"), "only U+E000 to U+F8FF is private use")

	require.Equal(t, LongFormMark+"<p>a</p>", MarkLongForm("\uE002\uE002<p>a</p>"))
	require.Equal(t, "", MarkLongForm("\uE002"), "nothing but a forged mark is empty content")
	require.Equal(t, "", MarkLongForm(""))
}
