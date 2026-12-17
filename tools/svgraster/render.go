package svgraster

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/png"
	"io"
	"math"
	"time"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
)

const (
	// TargetSize is the length of the longest side of the picture, in pixels.  An SVG has no
	// natural pixel size, so every one is drawn at this size and left for the media server to shrink.
	TargetSize = 1024

	maxAspect       = 32               // Most extreme width:height ratio accepted
	maxConcurrent   = 4                // Renders in flight at once, per process
	maxViewBoxValue = float64(1 << 30) // Largest coordinate a viewBox may name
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

		result, err := render(ctx, data)
		done <- outcome{result: result, err: err}
	}()

	select {
	case result := <-done:
		return result.result, result.err

	case <-ctx.Done():
		return nil, fmt.Errorf("svg render ran out of time: %w", ctx.Err())
	}
}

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
	dasher := rasterx.NewDasher(width, height, scanner)

	icon.SetTarget(0, 0, float64(width), float64(height))

	// RULE: draw path by path rather than with icon.Draw, so a spent time budget stops the work
	// between paths instead of letting it run on after the caller has gone.
	for index := range icon.SVGPaths {

		if err := ctx.Err(); err != nil {
			return nil, fmt.Errorf("svg render stopped: %w", err)
		}

		icon.SVGPaths[index].DrawTransformed(dasher, 1, icon.Transform)
	}

	var buffer bytes.Buffer
	encoder := png.Encoder{CompressionLevel: png.BestSpeed}

	if err := encoder.Encode(&buffer, canvas); err != nil {
		return nil, fmt.Errorf("encoding png: %w", err)
	}

	return &Result{PNG: buffer.Bytes(), Width: width, Height: height}, nil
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
