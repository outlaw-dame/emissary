package convert

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// hostile is markup that must never get through, each with something that must not appear in the answer
var hostile = map[string]struct{ input, banned string }{
	"script tag":         {`<p>hi</p><script>alert(1)</script>`, "alert"},
	"onerror":            {`<img src=x onerror="alert(1)">`, "onerror"},
	"onclick on a link":  {`<a href="https://example.com" onclick="alert(1)">x</a>`, "onclick"},
	"javascript href":    {`<a href="javascript:alert(1)">x</a>`, "javascript"},
	"mixed case scheme":  {`<a href="JaVaScRiPt:alert(1)">x</a>`, "alert"},
	"tabbed scheme":      {"<a href=\"java\tscript:alert(1)\">x</a>", "alert"},
	"entity scheme":      {`<a href="&#106;avascript:alert(1)">x</a>`, "alert"},
	"data url":           {`<a href="data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg==">x</a>`, "data:"},
	"vbscript":           {`<a href="vbscript:msgbox(1)">x</a>`, "vbscript"},
	"svg":                {`<svg onload="alert(1)"><script>alert(2)</script></svg>`, "svg"},
	"svg animate":        {`<svg><animate onbegin="alert(1)" attributeName="x"></animate></svg>`, "onbegin"},
	"style tag":          {`<style>body{background:url(javascript:alert(1))}</style>ok`, "background"},
	"style attribute":    {`<p style="background:url(javascript:alert(1))">x</p>`, "style="},
	"iframe":             {`<iframe src="https://evil.example"></iframe>`, "iframe"},
	"object and embed":   {`<object data="x"></object><embed src="x">`, "embed"},
	"form":               {`<form action="https://evil.example"><input name="a"><button>go</button></form>`, "form"},
	"meta refresh":       {`<meta http-equiv="refresh" content="0;url=https://evil.example">`, "refresh"},
	"base":               {`<base href="https://evil.example/">`, "evil"},
	"image":              {`<img src="https://tracker.example/pixel.gif">`, "tracker"},
	"nested malformed":   {`<p><<script>script>alert(1)<</script>/script>`, "<script"},
	"unclosed tag":       {`<a href="https://example.com" <script>alert(1)</script>`, "<script"},
	"broken attribute":   {`<a href="https://example.com"onmouseover="alert(1)">x</a>`, "onmouseover"},
	"null byte":          {"<scr\x00ipt>alert(1)</scr\x00ipt>", "<script"},
	"null in scheme":     {"<a href=\"java\x00script:alert(1)\">x</a>", "alert"},
	"entity encoded tag": {`&lt;script&gt;alert(1)&lt;/script&gt;`, "<script"},
	"class injection":    {`<span class="mention" onmouseover="alert(1)">x</span>`, "onmouseover"},
	"foreign class":      {`<span class="fixed inset-0 z-50">x</span>`, "inset-0"},
	"template":           {`<template><script>alert(1)</script></template>`, "alert"},
	"math":               {`<math><mi xlink:href="javascript:alert(1)">x</mi></math>`, "javascript"},
	"mailto injection":   {`<a href="mailto:a@b.example?body=x" target="_self" ping="https://evil.example">x</a>`, "evil"},
	"target override":    {`<a href="https://example.com" target="_top">x</a>`, "_top"},
	"comment":            {`<!--[if IE]><script>alert(1)</script><![endif]-->`, "alert"},
	"cdata":              {`<![CDATA[<script>alert(1)</script>]]>`, "<script"},
}

func TestMastodonHTML_RemovesHostileMarkup(t *testing.T) {

	for name, test := range hostile {
		t.Run(name, func(t *testing.T) {
			result := MastodonHTML(test.input)
			require.NotContains(t, strings.ToLower(result), strings.ToLower(test.banned), result)
			require.NotContains(t, result, "<script")
			require.NotContains(t, result, "<img")
			require.NotContains(t, result, "<svg")
		})
	}
}

func TestMastodonHTML_KeepsMastodonMarkup(t *testing.T) {

	tests := map[string]string{
		"paragraphs and breaks": `<p>one<br>two</p><p>three</p>`,
		"formatting":            `<p><strong>a</strong> <em>b</em> <b>c</b> <i>d</i> <u>e</u> <s>f</s> <del>g</del> <code>h</code></p>`,
		"lists":                 `<ul><li>a</li><li>b</li></ul><ol><li>c</li></ol>`,
		"quote and pre":         `<blockquote><p>q</p></blockquote><pre><code>x := 1</code></pre>`,
		"mention":               `<p><span class="h-card"><a href="https://example.com/@alice" class="u-url mention" rel="nofollow noopener noreferrer" target="_blank">@<span>alice</span></a></span> hi</p>`,
		"hashtag":               `<p><a href="https://example.com/tags/go" class="mention hashtag" rel="tag nofollow noopener noreferrer" target="_blank">#<span>go</span></a></p>`,
		"truncated link":        `<p><a href="https://example.com/a/very/long/path" rel="nofollow noopener noreferrer" target="_blank"><span class="invisible">https://</span><span class="ellipsis">example.com/a/ver</span><span class="invisible">y/long/path</span></a></p>`,
		"plain text":            `just text`,
		"emoji and unicode":     `<p>héllo 👩‍👩‍👧 日本語 مرحبا</p>`,
		"escaped text":          `<p>1 &lt; 2 &amp;&amp; 3 &gt; 2</p>`,
		"abbr and ruby":         `<p><abbr title="HyperText Markup Language">HTML</abbr> <ruby>漢<rp>(</rp><rt>kan</rt><rp>)</rp></ruby></p>`,
		"numbered list":         `<ol start="3" reversed=""><li value="5">a</li></ol>`,
		"quote with cite":       `<blockquote cite="https://example.com/source"><p>q</p></blockquote>`,
	}

	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, input, MastodonHTML(input))
		})
	}
}

func TestMastodonHTML_MarksLinksUntrusted(t *testing.T) {

	result := MastodonHTML(`<a href="https://example.com/x">x</a><a href="https://example.com/y" rel="me">y</a>`)

	for _, rel := range []string{"nofollow", "noopener", "noreferrer"} {
		require.Equal(t, 2, strings.Count(result, rel), result)
	}

	require.Contains(t, result, `rel="me nofollow`, "a rel of me is kept")
	require.Contains(t, result, `target="_blank"`)
}

func TestMastodonHTML_LinkSchemes(t *testing.T) {

	require.Contains(t, MastodonHTML(`<a href="http://example.com">x</a>`), `href="http://example.com"`)
	require.Contains(t, MastodonHTML(`<a href="mailto:a@example.com">x</a>`), `href="mailto:a@example.com"`)

	// A relative link means nothing in a post that left its server
	require.NotContains(t, MastodonHTML(`<a href="/profile">x</a>`), "href")
	require.NotContains(t, MastodonHTML(`<a href="//evil.example/x">x</a>`), "evil")
	require.NotContains(t, MastodonHTML(`<a href="ftp://example.com/x">x</a>`), "ftp")
}

func TestMastodonHTML_DropsScriptContents(t *testing.T) {
	require.Equal(t, `<p>before</p><p>after</p>`, MastodonHTML(`<p>before</p><script>var secret = 1;</script><style>.a{}</style><p>after</p>`))
}

// The text inside these elements was never meant to be read as part of the post
func TestMastodonHTML_DropsHiddenContents(t *testing.T) {

	for _, input := range []string{
		`<svg><text>hidden</text></svg>`,
		`<math><mtext>hidden</mtext></math>`,
		`<template>hidden</template>`,
		`<textarea>hidden</textarea>`,
		`<select><option>hidden</option></select>`,
	} {
		require.Equal(t, "<p>ok</p>", MastodonHTML("<p>ok</p>"+input), input)
	}
}

func TestMastodonHTML_Bounds(t *testing.T) {

	t.Run("huge input is cut off", func(t *testing.T) {
		input := "<p>" + strings.Repeat("a", 10*MastodonMaxHTML) + "</p>"
		result := MastodonHTML(input)
		require.LessOrEqual(t, len(result), MastodonMaxHTML+64)
	})

	t.Run("a cut never splits a character", func(t *testing.T) {
		input := strings.Repeat("é", MastodonMaxHTML)
		result := MastodonHTML(input)
		require.True(t, strings.ToValidUTF8(result, "") == result)
	})

	t.Run("deep nesting is flattened", func(t *testing.T) {
		input := strings.Repeat("<blockquote>", 50000) + "deep" + strings.Repeat("</blockquote>", 50000)
		result := MastodonHTML(input)
		require.LessOrEqual(t, markupDepth(result), 1)
		require.Contains(t, result, "<p>")
	})

	t.Run("nesting at the limit is kept", func(t *testing.T) {
		input := strings.Repeat("<blockquote>", MastodonMaxDepth) + "ok" + strings.Repeat("</blockquote>", MastodonMaxDepth)
		require.Equal(t, input, MastodonHTML(input))
	})

	t.Run("many unclosed tags stay bounded", func(t *testing.T) {
		input := strings.Repeat("<p><a href=\"https://example.com\">", 20000)
		start := time.Now()
		result := MastodonHTML(input)
		require.Less(t, time.Since(start), 5*time.Second)
		require.LessOrEqual(t, markupDepth(result), MastodonMaxDepth)
	})

	t.Run("invalid UTF-8 and control characters", func(t *testing.T) {
		require.Equal(t, "<p>ab</p>", MastodonHTML("<p>a\x00\x1b\x7f\xffb</p>"))
	})
}

func TestMastodonHTML_Headings(t *testing.T) {

	require.Equal(t, `<p><strong>Title</strong></p><p>body</p>`, MastodonHTML(`<h2 id="x" onclick="alert(1)">Title</h2><p>body</p>`))
	require.Equal(t, `<p><strong>A</strong></p>`, MastodonHTML(`<H1>A</H1 >`))

	// A tag that only starts like a heading is not one
	require.Equal(t, `x`, MastodonHTML(`<header>x</header>`))
	require.Equal(t, `<p>hr</p>`, MastodonHTML(`<p>hr</p><hr>`))
}

func TestMastodonHTML_UnsafeCite(t *testing.T) {
	require.Equal(t, `<blockquote>q</blockquote>`, MastodonHTML(`<blockquote cite="javascript:alert(1)">q</blockquote>`))
}

func TestMastodonHTML_Empty(t *testing.T) {
	require.Equal(t, "", MastodonHTML(""))
}

func TestMastodonText(t *testing.T) {

	tests := map[string]string{
		"":                                    "",
		"plain name":                          "plain name",
		"Tom & Jerry":                         "Tom & Jerry",
		"1 < 2":                               "1 < 2",
		"<3 love":                             "<3 love",
		"line one\nline two":                  "line one\nline two",
		"<b>bold</b> name":                    "bold name",
		"<script>alert(1)</script>name":       "name",
		`<img src=x onerror=alert(1)>alt`:     "alt",
		"a\x00b\x1bc":                         "abc",
		"ok \xff\xfe bad bytes":               "ok  bad bytes",
		"\ufeffzero width mark":               "zero width mark",
		`<a href="javascript:alert(1)">x</a>`: "x",
		"👩‍👩‍👧 family":                        "👩‍👩‍👧 family",
	}

	for input, expected := range tests {
		require.Equal(t, expected, MastodonText(input), input)
	}

	require.LessOrEqual(t, len(MastodonText(strings.Repeat("x", 10*MastodonMaxText))), MastodonMaxText)
}

func TestMastodonURL(t *testing.T) {

	for _, good := range []string{"https://example.com/a?b=c#d", "http://example.com", "HTTPS://EXAMPLE.COM/x"} {
		require.Equal(t, good, MastodonURL(good))
	}

	for _, bad := range []string{
		"", "javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,x", "vbscript:x", "file:///etc/passwd",
		" javascript:alert(1)", "java\tscript:alert(1)", "java\nscript:alert(1)", "https://example.com/\x00",
		"https://exa mple.com/%zz", "blob:https://example.com/x", "https://example.com/" + strings.Repeat("a", 3000),
	} {
		require.Equal(t, "", MastodonURL(bad), bad)
	}
}

func BenchmarkMastodonHTML(b *testing.B) {

	post := strings.Repeat(`<p><span class="h-card"><a href="https://example.com/@a" class="u-url mention">@<span>a</span></a></span> hello <a href="https://example.com/t">link</a><script>x</script></p>`, 20)

	b.ReportAllocs()

	for b.Loop() {
		MastodonHTML(post)
	}
}

func BenchmarkMastodonHTML_Huge(b *testing.B) {

	post := strings.Repeat("<blockquote><p>x", 1<<20)

	b.ReportAllocs()

	for b.Loop() {
		MastodonHTML(post)
	}
}
