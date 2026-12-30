package svgraster

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/benpate/derp"
)

// ContentType is the media type that Sniff recognizes.
const ContentType = "image/svg+xml"

// ConvertUpload replaces an uploaded SVG with a PNG drawn from it, so the stored file, the
// recorded content type, and every response are a raster image and the SVG itself is never kept.
// It returns a reader over the PNG, the filename with its extension changed to ".png", and the
// picture's dimensions.  A file the renderer refuses is a bad request; one it could not get to
// (too busy, out of time) is a server error that the caller may retry.
func ConvertUpload(ctx context.Context, source io.Reader, filename string) (io.Reader, string, int, int, error) {

	const location = "svgraster.ConvertUpload"

	result, err := Rasterize(ctx, source)

	if err != nil {

		if errors.Is(err, ErrRejected) {
			return nil, "", 0, 0, derp.BadRequest(location, "This SVG cannot be used: "+reason(err), filename)
		}

		return nil, "", 0, 0, derp.Wrap(err, location, "Unable to convert SVG to an image", filename)
	}

	return bytes.NewReader(result.PNG), pngFilename(filename), result.Width, result.Height, nil
}

// IsRejected reports whether an error from ConvertUpload says the file itself was refused, as
// opposed to the renderer being too busy or out of time.  Only the first is worth giving up on.
func IsRejected(err error) bool {
	return (err != nil) && (derp.ErrorCode(err) == http.StatusBadRequest)
}

// reason returns the short, document-free explanation inside a rejection.
func reason(err error) string {
	return strings.TrimPrefix(err.Error(), ErrRejected.Error()+": ")
}

// pngFilename swaps a filename's extension for ".png", keeping only its final path element.
func pngFilename(filename string) string {

	name := filepath.Base(strings.ReplaceAll(filename, `\`, "/"))
	name = strings.TrimSuffix(name, filepath.Ext(name))

	if name == "" || name == "." || name == "/" {
		name = "image"
	}

	return name + ".png"
}
