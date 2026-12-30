package svgraster

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/png"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const (
	svgOpen = `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 100 100">`
	redDot  = svgOpen + `<rect width="100" height="100" fill="#ff0000"/></svg>`
)

func TestSniff(t *testing.T) {

	table := []struct {
		name     string
		header   string
		expected bool
	}{
		{"bare svg", `<svg xmlns="http://www.w3.org/2000/svg"/>`, true},
		{"xml prolog", `<?xml version="1.0" encoding="UTF-8"?><svg width="1"/>`, true},
		{"prolog comment doctype", "\xEF\xBB\xBF<?xml version=\"1.0\"?>\n<!-- made by hand -->\n<!DOCTYPE svg PUBLIC \"-//W3C//DTD SVG 1.1//EN\" \"http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd\">\n<svg>", true},
		{"upper case", `<SVG>`, true},
		{"no space after name", `<svgfoo>`, false},
		{"html", `<html><svg></svg></html>`, false},
		{"plain xml", `<?xml version="1.0"?><note/>`, false},
		{"unterminated prolog", `<?xml version="1.0"`, false},
		{"unterminated comment", `<!-- <svg>`, false},
		{"png", "\x89PNG\r\n\x1a\n", false},
		{"empty", ``, false},
	}

	for _, row := range table {
		require.Equal(t, row.expected, Sniff([]byte(row.header)), row.name)
	}
}

func rasterize(t *testing.T, document string) (*Result, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return Rasterize(ctx, strings.NewReader(document))
}

func TestRasterize_DrawsPixels(t *testing.T) {

	result, err := rasterize(t, `<?xml version="1.0"?>`+redDot)
	require.NoError(t, err)
	require.Equal(t, TargetSize, result.Width)
	require.Equal(t, TargetSize, result.Height)

	decoded, err := png.Decode(bytes.NewReader(result.PNG))
	require.NoError(t, err)
	red, green, blue, alpha := decoded.At(500, 500).RGBA()
	require.Equal(t, [4]uint32{0xffff, 0, 0, 0xffff}, [4]uint32{red, green, blue, alpha})
}

func TestRasterize_KeepsAspectRatio(t *testing.T) {

	result, err := rasterize(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 300 100"><rect width="300" height="100"/></svg>`)
	require.NoError(t, err)
	require.Equal(t, 1024, result.Width)
	require.Equal(t, 341, result.Height)
}

func TestRasterize_AllowsLocalReferencesAndEmbeddedRasters(t *testing.T) {

	document := svgOpen + `<defs><circle id="c" r="10"/><linearGradient id="g"><stop offset="0" stop-color="red"/><stop offset="1" stop-color="blue"/></linearGradient></defs><use xlink:href="#c" x="50" y="50" fill="url(#g)"/>` +
		`<image href="data:image/png;base64,iVBORw0KGgo=" width="10" height="10"/></svg>`

	_, err := rasterize(t, document)
	require.NoError(t, err)
}

// hostile lists documents that must be refused before anything is drawn.
var hostile = map[string]string{
	"script element":      svgOpen + `<script>alert(1)</script></svg>`,
	"onload attribute":    `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)" viewBox="0 0 1 1"/>`,
	"onclick child":       svgOpen + `<rect width="1" height="1" onclick="alert(1)"/></svg>`,
	"mixed case handler":  svgOpen + `<rect width="1" height="1" OnMouseOver="alert(1)"/></svg>`,
	"foreignObject":       svgOpen + `<foreignObject width="100" height="100"><body xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></body></foreignObject></svg>`,
	"foreignObject case":  svgOpen + `<foreignobject/></svg>`,
	"xlink javascript":    svgOpen + `<a xlink:href="javascript:alert(1)"><rect width="1" height="1"/></a></svg>`,
	"href javascript":     svgOpen + `<a href="  jav&#x09;ascript:alert(1)"><rect width="1" height="1"/></a></svg>`,
	"external use":        svgOpen + `<use xlink:href="http://evil.example/x.svg#a"/></svg>`,
	"relative use":        svgOpen + `<use href="other.svg#a"/></svg>`,
	"file use":            svgOpen + `<use href="file:///etc/passwd"/></svg>`,
	"metadata image":      svgOpen + `<image href="http://169.254.169.254/latest/meta-data/" width="10" height="10"/></svg>`,
	"data svg image":      svgOpen + `<image href="data:image/svg+xml;base64,PHN2Zy8+" width="10" height="10"/></svg>`,
	"data html href":      svgOpen + `<a href="data:text/html;base64,PHNjcmlwdD4="><rect/></a></svg>`,
	"css url attribute":   svgOpen + `<rect width="1" height="1" style="fill:url(http://evil.example/a.svg#x)"/></svg>`,
	"css url spaced":      svgOpen + `<rect width="1" height="1" fill="url( 'http://169.254.169.254/' )"/></svg>`,
	"css import":          svgOpen + `<style>@import url(http://evil.example/a.css);</style></svg>`,
	"css import quoted":   svgOpen + `<style>@import "http://evil.example/a.css";</style></svg>`,
	"css url in style":    svgOpen + `<style>rect{fill:url(http://evil.example/x)}</style></svg>`,
	"css escaped url":     svgOpen + `<style>rect{fill:\75rl(http://evil.example/x)}</style></svg>`,
	"css javascript":      svgOpen + `<rect style="background:javascript:alert(1)"/></svg>`,
	"animate sets href":   svgOpen + `<a href="#x"><set attributeName="href" to="javascript:alert(1)"/></a></svg>`,
	"animate sets xlink":  svgOpen + `<a><animate attributeName="xlink:href" values="javascript:alert(1)"/></a></svg>`,
	"iframe":              svgOpen + `<iframe src="http://evil.example"/></svg>`,
	"stylesheet pi":       `<?xml-stylesheet href="http://evil.example/a.css"?>` + redDot,
	"billion laughs":      `<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY a "aaaaaaaaaa"><!ENTITY b "&a;&a;&a;&a;&a;&a;&a;&a;&a;&a;"><!ENTITY c "&b;&b;&b;&b;&b;&b;&b;&b;&b;&b;">]><svg xmlns="http://www.w3.org/2000/svg"><text>&c;</text></svg>`,
	"unused entity":       `<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY a "aaaa">]><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"/>`,
	"xxe file":            `<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><svg xmlns="http://www.w3.org/2000/svg"><text>&xxe;</text></svg>`,
	"xxe external dtd":    `<!DOCTYPE svg SYSTEM "http://evil.example/x.dtd" [ ]><svg xmlns="http://www.w3.org/2000/svg"/>`,
	"entity directive":    `<!ENTITY a "b"><svg xmlns="http://www.w3.org/2000/svg"/>`,
	"undeclared entity":   svgOpen + `<text>&nope;</text></svg>`,
	"not svg":             `<html xmlns="http://www.w3.org/1999/xhtml"><body/></html>`,
	"svg not at root":     `<div><svg xmlns="http://www.w3.org/2000/svg"/></div>`,
	"empty":               ``,
	"not xml":             `<svg`,
	"other encoding":      `<?xml version="1.0" encoding="UTF-16"?><svg xmlns="http://www.w3.org/2000/svg"/>`,
	"no size":             `<svg xmlns="http://www.w3.org/2000/svg"/>`,
	"zero viewBox":        `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 0 0"/>`,
	"negative viewBox":    `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 -5 10"/>`,
	"giant viewBox":       `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1e300 1e300"/>`,
	"sliver viewBox":      `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100000 1"/>`,
	"too many elements":   svgOpen + strings.Repeat(`<g/>`, maxElements) + `</svg>`,
	"too deep":            svgOpen + strings.Repeat(`<g>`, maxDepth) + strings.Repeat(`</g>`, maxDepth) + `</svg>`,
	"too many uses":       svgOpen + `<defs><g id="a"/></defs>` + strings.Repeat(`<use href="#a"/>`, maxUses+1) + `</svg>`,
	"too many attributes": `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1" ` + manyAttributes(maxAttributes+1) + `/>`,
	"too large":           svgOpen + `<!--` + strings.Repeat("a", MaxBytes) + `--></svg>`,
}

func manyAttributes(count int) string {
	var builder strings.Builder
	for index := range count {
		fmt.Fprintf(&builder, `a%d="1" `, index)
	}
	return builder.String()
}

func TestRasterize_RefusesHostileDocuments(t *testing.T) {

	for name, document := range hostile {
		t.Run(name, func(t *testing.T) {
			result, err := rasterize(t, document)
			require.Nil(t, result)
			require.ErrorIs(t, err, ErrRejected)
		})
	}
}

// Rasterize reads at most one byte more than the limit, so the size check inside validate is a second line of defence that this reaches directly.
func TestValidate_RefusesALargeDocument(t *testing.T) {

	err := validate(append([]byte(redDot), make([]byte, MaxBytes)...))

	require.ErrorIs(t, err, ErrRejected)
	require.Contains(t, err.Error(), "larger than")
}

// The error text goes into logs and API responses, so it must never repeat the document.
func TestRasterize_ErrorsDoNotEchoTheDocument(t *testing.T) {

	_, err := rasterize(t, svgOpen+`<a href="javascript:SECRET_TOKEN"/></svg>`)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "SECRET_TOKEN")
}

func TestRasterize_NestedDocumentJustInsideTheLimits(t *testing.T) {

	document := svgOpen + strings.Repeat(`<g>`, maxDepth-2) + `<rect width="5" height="5"/>` + strings.Repeat(`</g>`, maxDepth-2) + `</svg>`

	_, err := rasterize(t, document)
	require.NoError(t, err)
}

// A heavy but legal document must finish inside a bound on time and memory, and a document that
// cannot must stop at the time budget instead of running on.
func TestRasterize_ResourceBounds(t *testing.T) {

	var heavy strings.Builder
	heavy.WriteString(svgOpen)
	for range maxElements - 10 {
		heavy.WriteString(`<rect width="100" height="100" fill="#123456" stroke="#654321" stroke-width="9" stroke-dasharray="1 1" opacity="0.5"/>`)
	}
	heavy.WriteString(`</svg>`)

	t.Run("heavy document stops at the time budget", func(t *testing.T) {

		previous := renderTimeout
		renderTimeout = 300 * time.Millisecond
		t.Cleanup(func() { renderTimeout = previous })

		start := time.Now()
		result, err := Rasterize(context.Background(), strings.NewReader(heavy.String()))

		require.Nil(t, result)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.NotErrorIs(t, err, ErrRejected)
		require.Less(t, time.Since(start), 2*time.Second)

		// The render notices the spent budget between paths and frees its slot
		require.Eventually(t, func() bool { return len(renderSlots) == 0 }, 10*time.Second, 20*time.Millisecond)
	})

	t.Run("ordinary document is quick and small", func(t *testing.T) {

		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)

		start := time.Now()
		result, err := rasterize(t, redDot)
		elapsed := time.Since(start)

		runtime.ReadMemStats(&after)

		require.NoError(t, err)
		require.Less(t, elapsed, time.Second)
		require.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(64<<20), "one render allocates one canvas and one encoded image")
		require.Less(t, len(result.PNG), 1<<20)
	})
}

// heavyPath is one stroked path whose outline is enormous.  Each reversal under a very wide stroke
// makes edges far longer than the canvas, and 10 KB of it took 39 seconds to draw.
func heavyPath(repeats int) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000"><path fill="none" stroke="#000" stroke-width="900" d="M0 0` +
		strings.Repeat("l1000 1000 l-1000 -1000 l1000 0 ", repeats) + `"/></svg>`
}

// One heavy path must be refused quickly, and must give its render slot back, instead of
// running on for minutes after the caller has stopped waiting.
func TestRasterize_StopsOneHeavyPath(t *testing.T) {

	document := heavyPath(320)
	require.Greater(t, len(document), 10000)

	start := time.Now()
	result, err := Rasterize(context.Background(), strings.NewReader(document))

	require.Nil(t, result)
	require.ErrorIs(t, err, ErrRejected)
	require.Less(t, time.Since(start), 3*time.Second, "refused well inside the 5 second budget")
	require.Eventually(t, func() bool { return len(renderSlots) == 0 }, 3*time.Second, 10*time.Millisecond, "the slot is free again")
}

// A path that is cheap to draw but made of very many points must notice a spent budget in the
// middle of the path, not only between paths.
func TestRender_StopsInsideOnePath(t *testing.T) {

	document := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000"><path d="M0 0` + strings.Repeat("l1 1 l-1 0 ", 20000) + `z"/></svg>`

	_, err := render(context.Background(), []byte(document))
	require.NoError(t, err, "the same document draws when there is time")

	// The context is fine when the path starts and spent a moment later, as a deadline would be
	result, err := render(&expiringContext{Context: context.Background()}, []byte(document))
	require.Nil(t, result)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrRejected)
}

// expiringContext reports no error the first time it is asked, and a spent deadline ever after.
type expiringContext struct {
	context.Context
	asked atomic.Int64
}

func (ctx *expiringContext) Err() error {
	if ctx.asked.Add(1) == 1 {
		return nil
	}
	return context.DeadlineExceeded
}

// The deadline reaches a render that is already under way.
func TestRasterize_DeadlineStopsAPathUnderWay(t *testing.T) {

	previous := renderTimeout
	renderTimeout = 50 * time.Millisecond
	t.Cleanup(func() { renderTimeout = previous })

	document := `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000"><path d="M0 0` + strings.Repeat("l1 1 l-1 0 ", 100000) + `z"/></svg>`

	result, err := Rasterize(context.Background(), strings.NewReader(document))
	require.Nil(t, result)
	require.Error(t, err)
	require.Eventually(t, func() bool { return len(renderSlots) == 0 }, 3*time.Second, 10*time.Millisecond)
}

// zigzag is a stroked path of round-joined reversals whose edges run far past the canvas.  Each
// repeat adds about 150,000 pixels of traced outline, so the repeat count sets the work done.
func zigzag(repeats int) string {
	return `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000"><path fill="none" stroke="#000" stroke-width="900" stroke-linejoin="round" d="M0 0` +
		strings.Repeat("l10000 10000 l-10000 -10000 l10000 0 ", repeats) + `"/></svg>`
}

// The work budget has a size, and a test pins it.  A document at 3x the budget must be refused
// and one at a fifth of it must draw, so neither a budget raised a hundredfold nor a dropped
// unit conversion (which makes every document look 64 times bigger) goes unnoticed.
func TestRasterize_WorkBudgetHasItsSize(t *testing.T) {

	over, err := rasterize(t, zigzag(4000))
	require.Nil(t, over)
	require.ErrorIs(t, err, ErrRejected)

	under, err := rasterize(t, zigzag(300))
	require.NoError(t, err)
	require.NotEmpty(t, under.PNG)
}

// gradientRects is many full-canvas rectangles that share one gradient.  Each one is slow to fill
// and makes almost no outline points, so only a look at the clock between paths can stop it.
func gradientRects(stops int, rects int) string {

	var document strings.Builder
	document.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000"><defs><linearGradient id="g">`)

	for index := range stops {
		fmt.Fprintf(&document, `<stop offset="%.4f" stop-color="#%06x"/>`, float64(index)/float64(stops), (index*997)%0xffffff)
	}

	document.WriteString(`</linearGradient></defs>`)
	document.WriteString(strings.Repeat(`<rect width="1000" height="1000" fill="url(#g)"/>`, rects))
	document.WriteString(`</svg>`)

	return document.String()
}

// A document of many slow paths must stop between them when the deadline passes.  Filling all of
// these takes several seconds, so finishing quickly proves the check ran.
func TestRender_StopsBetweenPaths(t *testing.T) {

	document := gradientRects(30, 40)
	require.NoError(t, validate([]byte(document)), "the document is acceptable, only slow")

	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()

	start := time.Now()
	result, err := render(ctx, []byte(document))

	require.Nil(t, result)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.NotErrorIs(t, err, ErrRejected)
	require.Less(t, time.Since(start), 2500*time.Millisecond)
}

// currentColor means "the text colour", which the renderer cannot know.  A browser draws an SVG
// shown as an image in black, so every spelling of it becomes black instead of an error.
func TestRasterize_CurrentColorDrawsBlack(t *testing.T) {

	documents := map[string]string{
		"fill attribute":   svgOpen + `<rect width="100" height="100" fill="currentColor"/></svg>`,
		"stroke attribute": svgOpen + `<rect x="10" y="10" width="80" height="80" fill="none" stroke="currentColor" stroke-width="10"/></svg>`,
		"style property":   svgOpen + `<rect width="100" height="100" style="fill:CURRENTCOLOR"/></svg>`,
		"mixed case":       svgOpen + `<rect width="100" height="100" fill="CurrentColor"/></svg>`,
	}

	for name, document := range documents {
		result, err := rasterize(t, document)
		require.NoError(t, err, name)

		decoded, err := png.Decode(bytes.NewReader(result.PNG))
		require.NoError(t, err, name)

		red, green, blue, alpha := decoded.At(100, 500).RGBA()
		require.Equal(t, [4]uint32{0, 0, 0, 0xffff}, [4]uint32{red, green, blue, alpha}, name)
	}
}

// Swapping the keyword happens before the checks, so a document that uses it is held to all of them.
func TestRasterize_CurrentColorDocumentsStillFaceEveryGuard(t *testing.T) {

	documents := map[string]string{
		"external url":   svgOpen + `<rect width="1" height="1" fill="currentColor" style="fill:url(http://evil.example/a.svg#x)"/></svg>`,
		"script":         svgOpen + `<rect width="1" height="1" fill="currentColor"/><script>alert(1)</script></svg>`,
		"event handler":  svgOpen + `<rect width="1" height="1" fill="currentColor" onclick="alert(1)"/></svg>`,
		"too many nodes": svgOpen + `<g fill="currentColor">` + strings.Repeat(`<g/>`, maxElements) + `</g></svg>`,
	}

	for name, document := range documents {
		result, err := rasterize(t, document)
		require.Nil(t, result, name)
		require.ErrorIs(t, err, ErrRejected, name)
	}
}

// The swap shortens a document, so one that fit before still fits.
func TestFixCurrentColor(t *testing.T) {

	in := []byte(`fill="currentColor" stroke="CURRENTCOLOR" style="color:currentcolor"`)
	out := fixCurrentColor(in)

	require.Equal(t, `fill="#000000" stroke="#000000" style="color:#000000"`, string(out))
	require.LessOrEqual(t, len(out), len(in))
	require.Equal(t, []byte("no keyword here"), fixCurrentColor([]byte("no keyword here")))
}

// Only the whole keyword is swapped.  A longer name or an id reference is a different thing.
func TestFixCurrentColor_WholeKeywordOnly(t *testing.T) {

	untouched := []string{
		`fill="url(#currentColorGrad)"`,
		`id="currentColor2"`,
		`id="myCurrentColor"`,
		`fill="url(#currentColor)"`,
		`href="#currentcolor"`,
		`class="x-currentcolor"`,
		`class="currentcolor-dark"`,
		`class="currentcolor_x"`,
	}

	for _, text := range untouched {
		require.Equal(t, text, string(fixCurrentColor([]byte(text))), text)
	}

	swapped := map[string]string{
		`currentColor`:                     `#000000`,
		`fill=currentColor stroke=none`:    `fill=#000000 stroke=none`,
		`style="fill:CurrentColor;"`:       `style="fill:#000000;"`,
		`fill="currentColor currentColor"`: `fill="#000000 #000000"`,
		`stop-color="currentColor"/>`:      `stop-color="#000000"/>`,
	}

	for in, want := range swapped {
		require.Equal(t, want, string(fixCurrentColor([]byte(in))), in)
	}
}

// Each of these is a document that would otherwise draw, so only the check named in its label can be why it is refused.
func TestValidate_EachGuardRefusesItsOwnDocument(t *testing.T) {

	const viewBox = `viewBox="0 0 100 100"`

	table := map[string]string{
		"ISO-8859-1 declaration":  `<?xml version="1.0" encoding="ISO-8859-1"?>` + redDot,
		"UTF-16 declaration":      `<?xml version="1.0" encoding="UTF-16"?>` + redDot,
		"root is not svg":         `<g xmlns="http://www.w3.org/2000/svg" ` + viewBox + `><rect width="100" height="100"/></g>`,
		"set an href":             svgOpen + `<a><set attributeName="href" to="http://remote.example/x"/></a></svg>`,
		"animate an xlink:href":   svgOpen + `<a><animate attributeName="xlink:href" values="#a;#b"/></a></svg>`,
		"@import in a stylesheet": svgOpen + `<style>@import "remote.css";</style><rect width="100" height="100"/></svg>`,
		"@import in an attribute": svgOpen + `<rect width="100" height="100" style="@import 'remote.css'"/></svg>`,
		"image-set()":             svgOpen + `<rect width="100" height="100" style="fill:image-set('a.png' 1x)"/></svg>`,
		"src()":                   svgOpen + `<style>rect{fill:src("a.png")}</style><rect width="100" height="100"/></svg>`,
	}

	for name, document := range table {
		t.Run(name, func(t *testing.T) {
			require.ErrorIs(t, validate([]byte(document)), ErrRejected)
		})
	}

	// The same documents without the one offence are fine, so the table is not passing for another reason
	for name, document := range map[string]string{
		"UTF-8 declaration": `<?xml version="1.0" encoding="UTF-8"?>` + redDot,
		"svg root":          `<svg xmlns="http://www.w3.org/2000/svg" ` + viewBox + `><rect width="100" height="100"/></svg>`,
		"set a color":       svgOpen + `<rect width="100" height="100"><set attributeName="fill" to="red"/></rect></svg>`,
		"plain style":       svgOpen + `<style>rect{fill:red}</style><rect width="100" height="100"/></svg>`,
	} {
		require.NoError(t, validate([]byte(document)), name)
	}
}

// Whatever the renderer does with a document, a failure inside it is a refusal and not a crash.
func TestRasterize_RecoversFromARendererPanic(t *testing.T) {

	previous := drawDocument
	drawDocument = func(context.Context, []byte) (*Result, error) { panic("renderer blew up") }
	t.Cleanup(func() { drawDocument = previous })

	result, err := rasterize(t, redDot)
	require.Nil(t, result)
	require.ErrorIs(t, err, ErrRejected)
	require.NotContains(t, err.Error(), "blew up")
	require.Eventually(t, func() bool { return len(renderSlots) == 0 }, 3*time.Second, 10*time.Millisecond)
}

func TestRasterize_WaitsForARenderSlotThenGivesUp(t *testing.T) {

	for range maxConcurrent {
		renderSlots <- struct{}{}
	}

	t.Cleanup(func() {
		for range maxConcurrent {
			<-renderSlots
		}
	})

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	result, err := Rasterize(ctx, strings.NewReader(redDot))

	require.Nil(t, result)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.False(t, errors.Is(err, ErrRejected), "a busy renderer says nothing about the file")
}

func FuzzRasterize(f *testing.F) {

	f.Add(redDot)

	for _, document := range hostile {
		if len(document) < 4096 {
			f.Add(document)
		}
	}

	f.Fuzz(func(t *testing.T, document string) {

		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()

		result, err := Rasterize(ctx, strings.NewReader(document))

		if err != nil {
			require.Nil(t, result)
			return
		}

		// Whatever got through must be a bounded, decodable PNG
		require.LessOrEqual(t, result.Width, TargetSize)
		require.LessOrEqual(t, result.Height, TargetSize)

		decoded, err := png.Decode(bytes.NewReader(result.PNG))
		require.NoError(t, err)
		require.Equal(t, result.Width, decoded.Bounds().Dx())
	})
}

// FuzzSniff hunts for a header that makes Sniff panic or loop.
func FuzzSniff(f *testing.F) {
	f.Add([]byte(redDot))
	f.Add([]byte(`<?xml`))
	f.Fuzz(func(t *testing.T, header []byte) {
		_ = Sniff(header)
	})
}

// BenchmarkRasterize reports the time and memory of one render of an ordinary picture and of a document at the size limit.
func BenchmarkRasterize(b *testing.B) {

	var path strings.Builder
	path.WriteString(svgOpen + `<path fill="#369" stroke="#fc0" stroke-width="2" d="M0 0`)
	for path.Len() < MaxBytes-64 {
		fmt.Fprintf(&path, " L%d %d", (path.Len()*7919)%100, (path.Len()*104729)%100)
	}
	path.WriteString(`Z"/></svg>`)

	for name, document := range map[string]string{"ordinary": redDot, "one megabyte path": path.String()} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for range b.N {
				if _, err := Rasterize(context.Background(), strings.NewReader(document)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
