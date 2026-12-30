package mediaproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/gif" // registers the GIF decoder for image.Decode
	"image/jpeg"
	"image/png"

	"github.com/EmissarySocial/emissary/tools/svgraster"
	xdraw "golang.org/x/image/draw"
	_ "golang.org/x/image/webp" // registers the WebP decoder for image.Decode
)

// limits are the bounds for one purpose.
type limits struct {
	maxBytes  int64 // Largest download accepted
	maxPixels int64 // Largest picture accepted, in pixels, checked before anything is decoded
	maxSide   int   // The copy fits inside a square of this many pixels
}

func limitsFor(purpose Purpose) limits {

	switch purpose {

	case Avatar:
		return limits{maxBytes: 2 << 20, maxPixels: 4_000_000, maxSide: 512}

	case Header:
		return limits{maxBytes: 5 << 20, maxPixels: 8_000_000, maxSide: 1600}
	}

	return limits{maxBytes: 8 << 20, maxPixels: 12_000_000, maxSide: 1280}
}

// ErrUnsupported is returned for a file that is not a picture this package will redraw.
var ErrUnsupported = errors.New("not a supported picture")

// Result is a finished copy of a remote picture.
type Result struct {
	Body        []byte
	ContentType string
}

// Normalize draws a downloaded file again.  The file's own claims (its content type, its name) are
// ignored: the bytes must open as a PNG, JPEG, GIF, WebP or SVG, and a file that does not is refused.
// The copy has the first frame only, no metadata and no embedded profile, and fits inside the limits for
// its purpose.  A JPEG's EXIF orientation is applied to the pixels before the tag is dropped.  A picture with transparency comes back as PNG, anything else as JPEG.
func Normalize(ctx context.Context, data []byte, purpose Purpose) (*Result, error) {

	limit := limitsFor(purpose)

	if int64(len(data)) > limit.maxBytes {
		return nil, ErrUnsupported
	}

	// An SVG becomes a bounded PNG first, then goes through the same path as any other picture
	if svgraster.Sniff(data[:min(len(data), 512)]) {

		rendered, err := svgraster.Rasterize(ctx, bytes.NewReader(data))

		if err != nil {
			return nil, fmt.Errorf("%w: svg", ErrUnsupported)
		}

		data = rendered.PNG
	}

	config, format, err := image.DecodeConfig(bytes.NewReader(data))

	if err != nil || !knownFormat(format) {
		return nil, ErrUnsupported
	}

	if config.Width <= 0 || config.Height <= 0 || int64(config.Width)*int64(config.Height) > limit.maxPixels {
		return nil, ErrUnsupported
	}

	source, _, err := image.Decode(bytes.NewReader(data))

	if err != nil {
		return nil, ErrUnsupported
	}

	// Phone photos are stored in sensor order with a tag saying how to turn them.  The copy has no tag,
	// so the turn is made here, after shrinking because there are fewer pixels to move.
	picture := fit(source, limit.maxSide)

	if format == "jpeg" {
		picture = orient(picture, jpegOrientation(data))
	}

	return encode(picture)
}

// knownFormat is the pictures this package decodes.  Registering a decoder makes image.Decode
// accept it, so this list is the one place that says which are allowed.
func knownFormat(format string) bool {

	switch format {
	case "png", "jpeg", "gif", "webp":
		return true
	}

	return false
}

// fit shrinks a picture to fit inside a square, keeping its shape.  A picture that already fits is not touched.
func fit(source image.Image, side int) image.Image {

	bounds := source.Bounds()
	width, height := bounds.Dx(), bounds.Dy()

	if width <= side && height <= side {
		return source
	}

	if width >= height {
		height = max(1, height*side/width)
		width = side
	} else {
		width = max(1, width*side/height)
		height = side
	}

	target := image.NewNRGBA(image.Rect(0, 0, width, height))
	xdraw.ApproxBiLinear.Scale(target, target.Bounds(), source, bounds, xdraw.Over, nil)

	return target
}

// encode writes a picture as PNG when it has transparency and JPEG when it does not.
func encode(source image.Image) (*Result, error) {

	var buffer bytes.Buffer

	if hasAlpha(source) {

		encoder := png.Encoder{CompressionLevel: png.BestSpeed}

		if err := encoder.Encode(&buffer, source); err != nil {
			return nil, fmt.Errorf("encoding png: %w", err)
		}

		return &Result{Body: buffer.Bytes(), ContentType: "image/png"}, nil
	}

	// JPEG has no alpha, so the picture is flattened onto an opaque canvas first
	flat := image.NewRGBA(source.Bounds())
	draw.Draw(flat, flat.Bounds(), source, source.Bounds().Min, draw.Src)

	if err := jpeg.Encode(&buffer, flat, &jpeg.Options{Quality: 85}); err != nil {
		return nil, fmt.Errorf("encoding jpeg: %w", err)
	}

	return &Result{Body: buffer.Bytes(), ContentType: "image/jpeg"}, nil
}

// hasAlpha returns TRUE if any pixel of a picture is not fully opaque.
func hasAlpha(source image.Image) bool {

	if opaque, ok := source.(interface{ Opaque() bool }); ok {
		return !opaque.Opaque()
	}

	return true
}
