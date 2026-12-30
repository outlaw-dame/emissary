package mediaproxy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/gif"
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

	case Media:
		// 16 MiB matches what Mastodon accepts for an image upload, so a large photo that
		// loads from its home server today still loads here.  The pixel cap stays at 16 million:
		// each picture being drawn holds about four bytes a pixel, and four can run at once.
		return limits{maxBytes: 16 << 20, maxPixels: 16_000_000, maxSide: 2048}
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
//
// The one exception is an animated GIF drawn for the Media purpose, which keeps its frames (see
// animatedGIF).  An animated WebP has no safe encoder in Go, so even Media gets only its first frame.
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

	if format == "gif" && purpose == Media {

		if result := animatedGIF(ctx, data, config, limit); result != nil {
			return result, nil
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	source, _, err := image.Decode(bytes.NewReader(data))

	if err != nil {
		return nil, ErrUnsupported
	}

	// Phone photos are stored in sensor order with a tag saying how to turn them.  The copy has no tag,
	// so the turn is made here, after shrinking because there are fewer pixels to move.
	picture := fit(source, limit.maxSide)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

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

// decodeGIF is gif.DecodeAll, as a variable so a test can cancel the context while it runs.
var decodeGIF = gif.DecodeAll

const (
	gifMaxFrames = 100        // Most frames an animated GIF may have and still be redrawn
	gifMaxArea   = 64_000_000 // Most pixels all of a GIF's frames may add up to
)

// animatedGIF draws an animated GIF again with all of its frames.  It returns nil when the picture
// should take the first-frame path instead: it is not animated, it is over a limit, or anything
// goes wrong.  The frames are counted by reading the file's block structure, before anything is
// decoded, because a GIF can claim thousands of large frames in a few hundred bytes.  Comments,
// application extensions and other metadata are not copied.
func animatedGIF(ctx context.Context, data []byte, config image.Config, limit limits) *Result {

	if config.Width > limit.maxSide || config.Height > limit.maxSide {
		return nil
	}

	frames, ok := scanGIF(data, gifMaxFrames, gifMaxArea)

	if !ok || frames < 2 || ctx.Err() != nil {
		return nil
	}

	source, err := decodeGIF(bytes.NewReader(data))

	// The decode cannot be interrupted, so look again before the other long step
	if err != nil || len(source.Image) != frames || ctx.Err() != nil {
		return nil
	}

	redrawn := &gif.GIF{
		Image:           source.Image,
		Delay:           source.Delay,
		LoopCount:       source.LoopCount,
		Disposal:        source.Disposal,
		Config:          source.Config,
		BackgroundIndex: source.BackgroundIndex,
	}

	var buffer bytes.Buffer

	if err := gif.EncodeAll(&buffer, redrawn); err != nil || int64(buffer.Len()) > limit.maxBytes || ctx.Err() != nil {
		return nil
	}

	return &Result{Body: buffer.Bytes(), ContentType: "image/gif"}
}

// scanGIF walks the blocks of a GIF without decoding any of them, and returns how many pictures it
// holds.  ok is FALSE when the file is cut short or malformed, or has more than maxFrames pictures
// or more than maxArea pixels of them added together.  It reads each byte at most once and
// allocates nothing, so it is safe to run on a file nobody has vetted.
func scanGIF(data []byte, maxFrames int, maxArea int64) (frames int, ok bool) {

	// Header (6 bytes) and screen descriptor (7 bytes)
	if len(data) < 13 || (string(data[:6]) != "GIF87a" && string(data[:6]) != "GIF89a") {
		return 0, false
	}

	position := 13

	if data[10]&0x80 != 0 {
		position += 3 << ((data[10] & 0x07) + 1)
	}

	var area int64

	for position < len(data) {

		switch data[position] {

		case 0x3B: // Trailer
			return frames, frames > 0

		case 0x21: // Extension: a label, then sub-blocks
			position += 2
			position, ok = skipGIFSubBlocks(data, position)

			if !ok {
				return 0, false
			}

		case 0x2C: // Picture: 9 bytes of descriptor, a color table maybe, then LZW data
			if position+10 > len(data) {
				return 0, false
			}

			width := int64(data[position+5]) | int64(data[position+6])<<8
			height := int64(data[position+7]) | int64(data[position+8])<<8
			packed := data[position+9]

			frames++
			area += width * height

			if frames > maxFrames || area > maxArea {
				return 0, false
			}

			position += 10

			if packed&0x80 != 0 {
				position += 3 << ((packed & 0x07) + 1)
			}

			position++ // LZW minimum code size
			position, ok = skipGIFSubBlocks(data, position)

			if !ok {
				return 0, false
			}

		default:
			return 0, false
		}
	}

	return 0, false
}

// skipGIFSubBlocks moves past a run of length-prefixed sub-blocks, ending at the zero-length one.
func skipGIFSubBlocks(data []byte, position int) (int, bool) {

	for position < len(data) {

		size := int(data[position])
		position += 1 + size

		if size == 0 {
			return position, position <= len(data)
		}
	}

	return 0, false
}
