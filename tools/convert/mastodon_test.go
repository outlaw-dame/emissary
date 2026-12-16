package convert

import (
	"regexp"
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

	t.Run("stray closing tags do not hide the nesting after them", func(t *testing.T) {
		for name, input := range map[string]string{
			"closers then openers":   strings.Repeat("</b>", 5000) + strings.Repeat("<b>", 5000) + "x",
			"closers of other kinds": "<b>" + strings.Repeat("</i><b>", 5000) + "x",
			"closers between":        strings.Repeat("<b></i>", 5000) + "x",
			"closers of the same":    strings.Repeat("</blockquote>", 100) + strings.Repeat("<blockquote>", 100) + "x",
		} {
			result := MastodonHTML(input)
			require.LessOrEqual(t, markupDepth(result), 1, name)
			require.Less(t, len(result), 200, name)
		}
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

	t.Run("closers that match are counted as in a browser", func(t *testing.T) {
		require.Equal(t, 2, markupDepth("<b><i></i></b><b></b>"))
		require.Equal(t, 1, markupDepth("</b><b></b></i>"))
		require.Equal(t, 2, markupDepth("<b><i></b><u>"), "closing an outer element closes the inner one")
		require.Equal(t, 1, markupDepth("<br><br><b></b>"))
	})

	t.Run("invalid UTF-8 and control characters", func(t *testing.T) {
		require.Equal(t, "<p>ab</p>", MastodonHTML("<p>a\x00\x1b\x7f\xffb</p>"))
	})
}

// Block elements are removed, so each leaves a break or a space and the words on either side stay apart
func TestMastodonHTML_BlockElementsKeepTextApart(t *testing.T) {

	tests := map[string]string{
		"divs":                  `<div>a</div><div>b</div>`,
		"div after text":        `a<div>b</div>`,
		"div before text":       `<div>a</div>b`,
		"sections":              `<section>s</section><section>t</section>`,
		"article and aside":     `<article>one</article><aside>two</aside>`,
		"figure caption":        `<figure><figcaption>cap</figcaption></figure>after`,
		"header footer":         `<header>h</header><footer>f</footer>`,
		"table":                 `<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>`,
		"table with attributes": `<table class="x"><tbody><tr><th scope="col">a</th><td colspan="2">b</td></tr></tbody></table>`,
		"definition list":       `<dl><dt>term</dt><dd>meaning</dd></dl>`,
		"uppercase":             `<DIV>a</DIV><DIV>b</DIV>`,
		"hr":                    `a<hr>b`,
		"self closing hr":       `a<hr/>b`,
		"quoted bracket":        `<div title=">">a</div><div>b</div>`,
	}

	// No two words from different elements may fuse: every letter of the input comes out with something between it and the next
	for name, input := range tests {
		t.Run(name, func(t *testing.T) {
			result := MastodonHTML(input)
			text := regexp.MustCompile(`<[^>]*>`).ReplaceAllString(input, "|")

			for _, pair := range regexp.MustCompile(`[a-z]+\|+[a-z]+`).FindAllString(text, -1) {
				words := strings.Split(pair, "|")
				first, last := words[0], words[len(words)-1]
				require.NotContains(t, result, first+last, result)
			}
		})
	}

	// Exact results for the cases that matter most
	require.Equal(t, `a<br>b`, MastodonHTML(`<div>a</div><div>b</div>`))
	require.Equal(t, `a b<br>c`, MastodonHTML(`<table><tr><td>a</td><td>b</td></tr><tr><td>c</td></tr></table>`))
	require.Equal(t, `s<br>t`, MastodonHTML(`<section>s</section><section>t</section>`))
	require.Equal(t, `a b`, MastodonHTML(`a<div>b</div>`))
	require.Equal(t, `<p>x</p>`, MastodonHTML(`<div><p>x</p></div>`), "a wrapper around real content adds nothing at the ends")

	// A character that looks like a separator mark in the input is not one
	require.Equal(t, "xy z", MastodonHTML("x\uE001y<div>z</div>"))

	// Real paragraph breaks are not changed
	require.Equal(t, `<p>a</p><p>b</p>`, MastodonHTML(`<p>a</p><p>b</p>`))
}

// Numeric entities that decode to control or bidi characters are cleaned after they decode
func TestMastodonHTML_EntitiesDoNotBringBackControlCharacters(t *testing.T) {

	for input, want := range map[string]string{
		`<p>a&#1;b</p>`:       `<p>ab</p>`,
		`<p>a&#x7f;b</p>`:     `<p>ab</p>`,
		`<p>a&#x202e;b</p>`:   `<p>ab</p>`,
		`<p>a&#8238;b</p>`:    `<p>ab</p>`,
		`<p>a&#x2066;b</p>`:   `<p>ab</p>`,
		`<p>a&#0;b</p>`:       "<p>a\ufffdb</p>",
		`<p>a&#x200d;b</p>`:   "<p>a\u200db</p>",
		`<p>a&#xfe0f;b</p>`:   "<p>a\ufe0fb</p>",
		`<p>a&lt;b&amp;c</p>`: `<p>a&lt;b&amp;c</p>`,
	} {
		require.Equal(t, want, MastodonHTML(input), input)
	}

	// The same holds on the path that flattens deep markup
	deep := strings.Repeat("<blockquote>", 100) + "a&#x202e;b&#1;c"
	result := MastodonHTML(deep)
	require.NotContains(t, result, "\u202e")
	require.NotContains(t, result, "\x01")
}

func TestMastodonHTMLLimit(t *testing.T) {

	input := "<p>" + strings.Repeat("a", 10*1024) + "</p><p>tail</p>"
	result := MastodonHTMLLimit(input, 1024)
	require.LessOrEqual(t, len(result), 1024+16)
	require.NotContains(t, result, "tail")

	// The limit cannot raise the cap
	require.LessOrEqual(t, len(MastodonHTMLLimit(strings.Repeat("a", 2*MastodonMaxHTML), 10*MastodonMaxHTML)), MastodonMaxHTML)
}

func TestMastodonBlurhash(t *testing.T) {

	for _, good := range []string{"LEHV6nWB2yk8pyo0adR*.7kCMdnj", "L6PZfSi_.AyE_3t7t7R**0o#DgR4", "UBL_:rOpGG-oBUNHMdWB~pWBt7WBt7WBM{xu"} {
		require.Equal(t, good, MastodonBlurhash(good))
	}

	for _, bad := range []string{"", "short", "<script>alert(1)</script>", "LEHV6nWB2yk8\"onload=x", "LEHV6nWB2yk8 pyo0adR", strings.Repeat("A", 201), "LEHV6nWB2yk8\n"} {
		require.Equal(t, "", MastodonBlurhash(bad), bad)
	}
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

	// Plain text is not parsed, decoded or escaped.  Only control and bidi override characters go.
	tests := map[string]string{
		"":                                    "",
		"plain name":                          "plain name",
		"Tom & Jerry":                         "Tom & Jerry",
		"1 < 2":                               "1 < 2",
		"<3 love":                             "<3 love",
		"x<y and y>z":                         "x<y and y>z",
		"a<b":                                 "a<b",
		"AT&copy":                             "AT&copy",
		"&amp;lt;b&amp;gt;":                   "&amp;lt;b&amp;gt;",
		"line one\nline two":                  "line one\nline two",
		"<b>bold</b> name":                    "<b>bold</b> name",
		`<a href="javascript:alert(1)">x</a>`: `<a href="javascript:alert(1)">x</a>`,
		"a\x00b\x1bc":                         "abc",
		"a&#1;b":                              "a&#1;b",
		"ok \xff\xfe bad bytes":               "ok  bad bytes",
		"\ufeffzero width mark":               "zero width mark",
		"gpj.exe\u202etxt":                    "gpj.exetxt",
		"a\u2066b\u2067c\u2068d\u2069e":       "abcde",
		"a\u202ab\u202bc\u202cd\u202de":       "abcde",
		"👩‍👩‍👧 family":                        "👩‍👩‍👧 family",
		"می\u200cخواهم":                       "می\u200cخواهم",
		"क्\u200dष":                           "क्\u200dष",
		"❤\ufe0f \u2764":                      "❤\ufe0f \u2764",
	}

	for input, expected := range tests {
		require.Equal(t, expected, MastodonText(input), input)
	}

	require.LessOrEqual(t, len(MastodonText(strings.Repeat("x", 10*MastodonMaxText))), MastodonMaxText)
	require.LessOrEqual(t, len(MastodonString(strings.Repeat("x", 10*MastodonMaxHTML))), MastodonMaxHTML)
}

func TestMastodonURL(t *testing.T) {

	for _, good := range []string{"https://example.com/a?b=c#d", "http://example.com", "HTTPS://EXAMPLE.COM/x"} {
		require.Equal(t, good, MastodonURL(good))
	}

	for _, bad := range []string{
		"", "http:foo", "https:///path", "https://user:pass@example.com/", "https://@example.com/", "//example.com/x", "/relative",
		"https://example.com/\u202e", "javascript:alert(1)", "JaVaScRiPt:alert(1)", "data:text/html,x", "vbscript:x", "file:///etc/passwd",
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

// The private-use marks that stand in for removed block tags cannot be forged, whether typed, written as an entity, or hidden in a link
func TestMastodonHTML_SeparatorMarksCannotBeForged(t *testing.T) {

	for name, input := range map[string]struct{ input, want string }{
		"typed break mark":         {"a\uE001b<div>c</div>", "ab c"},
		"typed space mark":         {"a\uE000b<div>c</div>", "ab c"},
		"hex entity, break":        {"<p>a&#xE001;b</p><div>c</div>", "<p>ab</p> c"},
		"hex entity, lowercase":    {"<p>a&#xe000;b</p><div>c</div>", "<p>ab</p> c"},
		"hex entity, no semicolon": {"<p>a&#xE001</p><div>c</div>", "<p>a</p> c"},
		"decimal entity":           {"<p>a&#57345;b</p><div>c</div>", "<p>ab</p> c"},
		"leading zeros":            {"<p>a&#x0000E001;b</p><div>c</div>", "<p>ab</p> c"},
		"end of the area":          {"<p>a&#xF8FF;b</p><div>c</div>", "<p>ab</p> c"},
		"entity without block tag": {"<p>a&#xE001;b</p>", "<p>ab</p>"},
	} {
		t.Run(name, func(t *testing.T) {
			result := MastodonHTML(input.input)
			require.NotContains(t, result, "\uE001")
			require.NotContains(t, result, "\uE000")
			require.NotContains(t, result, "<br>", "a forged mark makes no line break")
			require.Equal(t, input.want, result)
		})
	}

	t.Run("hex entity without block tag", func(t *testing.T) {
		require.Equal(t, "<p>ab</p>", MastodonHTML("<p>a&#xE001;b</p>"))
	})

	// The characters either side of the private-use area are not touched
	require.Equal(t, "<p>a\uD7FFb\uF900c</p>", MastodonHTML("<p>a\uD7FFb\uF900c</p><div>"))

	// A block tag typed inside a link leaves no mark in it
	for _, input := range []string{`<a href="http://a/<div>x">y</a>`, `<a href="http://a/</div>x">y</a>`, `<a href="http://a/<hr>x">y</a>`, `<a href="http://a/<td>x">y</a>`} {
		result := MastodonHTML(input)
		require.NotContains(t, strings.ToLower(result), "%ee%80", input)
		require.NotContains(t, result, "\uE000")
		require.NotContains(t, result, "\uE001")
	}
}

func TestMastodonText_DropsPrivateUse(t *testing.T) {
	require.Equal(t, "ab", MastodonText("a\uE000\uE001\uF8FFb"))
	require.Equal(t, "a\uD7FF\uF900b", MastodonText("a\uD7FF\uF900b"))
	require.Equal(t, "ab", MastodonString("a\uE123b"))
}

func TestDropPrivateEntity(t *testing.T) {

	for input, want := range map[string]string{
		"&#xE000;":       "",
		"&#XF8FF":        "",
		"&#57344;":       "",
		"&#63743":        "",
		"&#xDFFF;":       "&#xDFFF;",
		"&#xF900;":       "&#xF900;",
		"&#57343;":       "&#57343;",
		"&#63744;":       "&#63744;",
		"&#65;":          "&#65;",
		"&#99999999999;": "&#99999999999;",
		"&#x1F600;":      "&#x1F600;",
	} {
		require.Equal(t, want, dropPrivateEntity(input), input)
	}
}
