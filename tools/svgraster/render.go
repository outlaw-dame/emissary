package svgraster

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"regexp"
	"time"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"golang.org/x/image/math/fixed"
)

const (
	// TargetSize is the length of the longest side of the picture, in pixels.  An SVG has no
	// natural pixel size, so every one is drawn at this size and left for the media server to shrink.
	TargetSize = 1024

	maxAspect       = 32               // Most extreme width:height ratio accepted
	maxConcurrent   = 4                // Renders in flight at once, per process
	maxViewBoxValue = float64(1 << 30) // Largest coordinate a viewBox may name

	// maxWork is the most outline length, in pixels, that one document may ask the rasterizer to
	// trace.  The cost of a draw grows with the length of every edge it fills, and a wide stroke
	// on a path that doubles back makes edges millions of pixels long, so a few hundred bytes
	// of path data can keep a core busy for minutes.  Ordinary artwork stays under a few
	// million; this is far above that and still finishes in a fraction of a second.
	maxWork = 2e8

	// checkEvery is how many path points go by between looks at the clock.
	checkEvery = 256
)

// renderTimeout is the time budget for one render, queueing included.  It is a variable so tests can shorten it.
var renderTimeout = 5 * time.Second

// renderSlots limits how many renders run at once.  A slot
// stays taken until its render really returns, even after the caller stopped waiting.
var renderSlots = make(chan struct{}, maxConcurrent)

// Result is a rasterized SVG.
type Result struct {
	PNG    []byte
	Width  int
	Height int
}

// Rasterize validates an SVG document and draws it as a PNG at TargetSize.  The document is
// never passed through to a client; only these pixels are.  An error that wraps ErrRejected
// means the file is unacceptable. Any other error means the work could not be done right now.
func Rasterize(ctx context.Context, source io.Reader) (*Result, error) {

	data, err := io.ReadAll(io.LimitReader(source, MaxBytes+1))

	if err != nil {
		return nil, fmt.Errorf("reading svg: %w", err)
	}

	// RULE: swap currentColor before validating, so the validator and the renderer read the same bytes.
	data = fixCurrentColor(data)

	if err := validate(data); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, renderTimeout)
	defer cancel()

	// Wait for a render slot
	select {
	case renderSlots <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("svg renderer is busy: %w", ctx.Err())
	}

	type outcome struct {
		result *Result
		err    error
	}

	done := make(chan outcome, 1)

	go func() {
		defer func() { <-renderSlots }()

		defer func() {
			if recovered := recover(); recovered != nil {
				done <- outcome{err: fmt.Errorf("%w: renderer failed on this document", ErrRejected)}
			}
		}()

		result, err := drawDocument(ctx, data)
		done <- outcome{result: result, err: err}
	}()

	select {
	case result := <-done:
		return result.result, result.err

	case <-ctx.Done():
		return nil, fmt.Errorf("svg render ran out of time: %w", ctx.Err())
	}
}

// currentColor matches the CSS keyword in any letter case, as a whole word.  The first group is the
// character before it and the second the one after, so a longer name such as currentColorGrad is
// left alone, and so is an id reference such as url(#currentColor).  Both groups are kept when the
// text is swapped.
var currentColor = regexp.MustCompile(`(?i)(^|[^\w#-])currentcolor($|[^\w-])`)

// blackHex is what currentColor becomes.  The keyword means "the colour of the surrounding
// text", which the renderer does not support and refuses.  A browser shows an SVG loaded through
// an <img> tag in black, so that is what icon sets that use it (Lucide, Phosphor) get here.
// It is shorter than the keyword, so a document that fit under MaxBytes still does.
const blackHex = "#000000"

// fixCurrentColor replaces every currentColor keyword in a document with black.
func fixCurrentColor(data []byte) []byte {
	// Two keywords with one separator between them ("currentColor currentColor") share that
	// character, which a single pass would skip, so the swap runs until nothing changes.
	for {
		swapped := currentColor.ReplaceAll(data, []byte("${1}"+blackHex+"${2}"))

		if bytes.Equal(swapped, data) {
			return data
		}

		data = swapped
	}
}

// drawDocument is render, as a variable so a test can make the renderer fail.
var drawDocument = render

// render draws a validated document.
func render(ctx context.Context, data []byte) (*Result, error) {

	icon, err := oksvg.ReadIconStream(bytes.NewReader(data), oksvg.IgnoreErrorMode)

	if err != nil {
		return nil, rejected("renderer could not read the document")
	}

	width, height, err := targetSize(icon.ViewBox.W, icon.ViewBox.H)

	if err != nil {
		return nil, err
	}

	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	scanner := rasterx.NewScannerGV(width, height, canvas, canvas.Bounds())
	guarded := &guardedScanner{Scanner: scanner, ctx: ctx}
	dasher := rasterx.NewDasher(width, height, guarded)

	icon.SetTarget(0, 0, float64(width), float64(height))

	// RULE: draw path by path rather than with icon.Draw, and watch the points inside each path
	// (see guardedScanner), so a spent time budget or an outsized job stops the work, even
	// when it is all in one path.
	if err := drawPaths(ctx, icon, dasher); err != nil {
		return nil, err
	}

	var buffer bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}

	if err := encoder.Encode(&buffer, canvas); err != nil {
		return nil, fmt.Errorf("encoding png: %w", err)
	}

	return &Result{PNG: buffer.Bytes(), Width: width, Height: height}, nil
}

// drawPaths draws every path of an icon, and turns a stop from the guardedScanner into an error.
func drawPaths(ctx context.Context, icon *oksvg.SvgIcon, dasher *rasterx.Dasher) (err error) {

	defer func() {
		if recovered := recover(); recovered != nil {
			stop, ok := recovered.(renderStop)

			if !ok {
				panic(recovered)
			}

			err = stop.err
		}
	}()

	for index := range icon.SVGPaths {

		if err := ctx.Err(); err != nil {
			return fmt.Errorf("svg render stopped: %w", err)
		}

		icon.SVGPaths[index].DrawTransformed(dasher, 1, icon.Transform)
	}

	return nil
}

// renderStop is what guardedScanner panics with to unwind out of the drawing library, which has no
// way to be told to stop.  drawPaths is the only place that catches it.
type renderStop struct {
	err error
}

// guardedScanner sits between the stroker and the rasterizer.  Every point of every outline passes
// through it, so it can stop a draw that is out of time or has asked for too much, which a check
// between paths cannot do when the whole cost is in one path.  The rasterizer's own fill runs
// as one call at the end of a path, so the size of the job is judged here, before it starts.
type guardedScanner struct {
	rasterx.Scanner
	ctx    context.Context
	last   fixed.Point26_6
	work   float64
	points int
}

func (scanner *guardedScanner) Start(point fixed.Point26_6) {
	scanner.check()
	scanner.last = point
	scanner.Scanner.Start(point)
}

func (scanner *guardedScanner) Line(point fixed.Point26_6) {
	scanner.check()

	scanner.work += math.Hypot(float64(point.X-scanner.last.X), float64(point.Y-scanner.last.Y)) / 64
	scanner.last = point

	if scanner.work > maxWork {
		panic(renderStop{err: rejected("the drawing is too complex")})
	}

	scanner.Scanner.Line(point)
}

// check looks at the clock every so often, as a look at every point would cost more than the point.
func (scanner *guardedScanner) check() {

	scanner.points++

	if scanner.points%checkEvery != 0 {
		return
	}

	if err := scanner.ctx.Err(); err != nil {
		panic(renderStop{err: fmt.Errorf("svg render stopped: %w", err)})
	}
}

// targetSize scales a document's declared size so its longest side is TargetSize.
func targetSize(viewWidth float64, viewHeight float64) (int, int, error) {

	for _, value := range []float64{viewWidth, viewHeight} {
		if math.IsNaN(value) || math.IsInf(value, 0) || (value <= 0) || (value > maxViewBoxValue) {
			return 0, 0, rejected("the document has no usable size")
		}
	}

	if (viewWidth/viewHeight > maxAspect) || (viewHeight/viewWidth > maxAspect) {
		return 0, 0, rejected("the document is too narrow")
	}

	scale := TargetSize / math.Max(viewWidth, viewHeight)
	width := max(1, int(math.Round(viewWidth*scale)))
	height := max(1, int(math.Round(viewHeight*scale)))

	// Clamped, so a hostile size can never make a canvas larger than TargetSize squared
	return min(width, TargetSize), min(height, TargetSize), nil
}
