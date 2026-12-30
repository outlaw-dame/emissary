package build

import (
	"bytes"
	"context"
	"image"
	pngcodec "image/png"
	"io"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
)

// TestContentTypeMatches verifies which uploaded content types are accepted, including wildcard categories
func TestContentTypeMatches(t *testing.T) {

	table := []struct {
		detected   string
		acceptType string
		expected   bool
	}{
		// Wildcard category matches
		{"image/png", "image/*", true},
		{"image/jpeg", "image/*", true},
		{"image/webp", "image/*", true},
		{"text/plain", "image/*", false},
		{"application/octet-stream", "image/*", false},
		{"audio/mpeg", "image/*", false},

		// "*/*" and empty patterns accept anything
		{"application/octet-stream", "*/*", true},
		{"text/plain", "", true},

		// Exact media-type matches
		{"image/png", "image/png", true},
		{"image/png", "image/jpeg", false},

		// Comma-separated lists (any match wins)
		{"image/webp", "image/png,image/webp", true},
		{"image/gif", "image/png,image/webp", false},
		{"audio/mpeg", "image/*,audio/*", true},

		// DetectContentType often appends "; charset=..." -- the media type still matches
		{"text/plain; charset=utf-8", "text/*", true},
		{"text/plain; charset=utf-8", "image/*", false},

		// Whitespace in the pattern list is tolerated
		{"image/png", " image/* , audio/* ", true},
	}

	for _, row := range table {
		result := contentTypeMatches(row.detected, row.acceptType)
		require.Equal(t, row.expected, result, "detected=%q accept=%q", row.detected, row.acceptType)
	}
}

// TestVerifyContentType_Reject confirms that a non-image payload (a text file
// masquerading as a .jpg) is rejected when the step only accepts images.
func TestVerifyContentType_Reject(t *testing.T) {

	source := strings.NewReader("this is definitely not an image, it is plain text")

	reader, contentType, err := verifyContentType(source, "photo.jpg", "image/*")

	require.Error(t, err)
	require.Nil(t, reader)
	require.Zero(t, contentType)
}

// TestVerifyContentType_AcceptImage confirms that a real image is accepted AND
// that the returned reader replays the full, unmodified byte stream.
func TestVerifyContentType_AcceptImage(t *testing.T) {

	// Minimal valid PNG header + body (enough for http.DetectContentType to sniff "image/png").
	png := []byte("\x89PNG\r\n\x1a\n" + strings.Repeat("payload-bytes", 100))

	reader, contentType, err := verifyContentType(bytes.NewReader(png), "photo.png", "image/*")

	require.Nil(t, err)
	require.NotNil(t, reader)
	require.Equal(t, "image/png", contentType)

	// The reader must replay every original byte, in order, with nothing lost or duplicated.
	roundTrip, err := io.ReadAll(reader)
	require.Nil(t, err)
	require.Equal(t, png, roundTrip)
}

// TestVerifyContentType_EmptyAcceptAllows confirms legacy behavior: when no accept
// pattern is configured, any file is accepted and the stream is replayed intact.
// The content-type is still detected, because it is recorded on the Attachment.
func TestVerifyContentType_EmptyAcceptAllows(t *testing.T) {

	payload := []byte("arbitrary non-image bytes")

	reader, contentType, err := verifyContentType(bytes.NewReader(payload), "notes.txt", "")

	require.Nil(t, err)
	require.NotNil(t, reader)
	require.Equal(t, "text/plain", contentType)

	roundTrip, err := io.ReadAll(reader)
	require.Nil(t, err)
	require.Equal(t, payload, roundTrip)
}

// TestVerifyContentType_Polyglot confirms that a file whose bytes pass the accept
// pattern is reported by its *sniffed* type, not the type its filename implies.
// An HTML document behind GIF magic bytes is "image/gif" here -- model.Attachment
// is what refuses to serve it inline.
func TestVerifyContentType_Polyglot(t *testing.T) {

	polyglot := []byte("GIF89a=1;\n<script>window.__xss=document.domain</script>")

	reader, contentType, err := verifyContentType(bytes.NewReader(polyglot), "poc.html", "image/*")

	require.Nil(t, err)
	require.NotNil(t, reader)
	require.Equal(t, "image/gif", contentType)
}

// TestVerifyContentType_AcceptFLAC confirms that a FLAC upload passes an "audio/*"
// accept pattern -- the file that started it all was rejected because the standard
// library cannot sniff FLAC.
func TestVerifyContentType_AcceptFLAC(t *testing.T) {

	flac := append([]byte("fLaC\x00\x00\x00\x22\x10\x00\x10\x00"), bytes.Repeat([]byte{0xA5}, 600)...)

	reader, contentType, err := verifyContentType(bytes.NewReader(flac), "02 Key 13 - Primavera 2024.flac", "audio/*")

	require.Nil(t, err)
	require.NotNil(t, reader)
	require.Equal(t, "audio/flac", contentType)

	// The reader must replay every original byte, in order, with nothing lost or duplicated.
	roundTrip, err := io.ReadAll(reader)
	require.Nil(t, err)
	require.Equal(t, flac, roundTrip)
}

// TestVerifyContentType_ShortFile confirms that a file smaller than the 512-byte
// sniff window is handled without error and replayed intact.
func TestVerifyContentType_ShortFile(t *testing.T) {

	payload := []byte("tiny")

	reader, _, err := verifyContentType(bytes.NewReader(payload), "tiny.txt", "")

	require.Nil(t, err)

	roundTrip, err := io.ReadAll(reader)
	require.Nil(t, err)
	require.Equal(t, payload, roundTrip)
}

// TestRoomLeft verifies how many new attachments a "fill" upload accepts, so that it never
// deletes an existing one to make room (QWERTY-COLLECTIONS: a photo carousel holds up to 64)
func TestRoomLeft(t *testing.T) {

	table := []struct {
		maximum  int
		existing int
		expected int
	}{
		{64, 0, 64}, // An empty post takes the whole maximum
		{64, 60, 4}, // Only the room that is left
		{64, 64, 0}, // A full post takes no more
		{10, 64, 0}, // A maximum lowered beneath what exists is never negative
		{1, 0, 1},   // The default maximum
	}

	for _, row := range table {
		require.Equal(t, row.expected, roomLeft(row.maximum, row.existing), "maximum=%d existing=%d", row.maximum, row.existing)
	}
}

// svgUploadHeader builds the multipart header a browser would send for one uploaded file.
func svgUploadHeader(t *testing.T, filename string, content []byte) *multipart.FileHeader {

	t.Helper()

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	part, err := writer.CreateFormFile("file", filename)
	require.NoError(t, err)
	_, err = part.Write(content)
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	form, err := multipart.NewReader(&body, writer.Boundary()).ReadForm(1 << 20)
	require.NoError(t, err)
	t.Cleanup(func() { _ = form.RemoveAll() })

	return form.File["file"][0]
}

const testSVG = `<?xml version="1.0"?><svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10" fill="#0a0"/></svg>`

// TestOpenUploads_SVGIsStoredAsPNG confirms that an uploaded SVG never reaches the media server
// as SVG: the step sees a PNG, with a PNG filename and content type.
func TestOpenUploads_SVGIsStoredAsPNG(t *testing.T) {

	header := svgUploadHeader(t, "my logo.svg", []byte(testSVG))

	uploads, err := openUploads(context.Background(), []*multipart.FileHeader{header}, "image/*")
	require.NoError(t, err)
	defer closeUploads(uploads)

	require.Len(t, uploads, 1)
	require.Equal(t, "image/png", uploads[0].contentType)
	require.Equal(t, "my logo.png", uploads[0].filename)

	stored, err := io.ReadAll(uploads[0].reader)
	require.NoError(t, err)

	config, err := pngcodec.DecodeConfig(bytes.NewReader(stored))
	require.NoError(t, err, "the stored bytes must be a PNG")
	require.Equal(t, 1024, config.Width)
	require.False(t, bytes.Contains(stored, []byte("<svg")), "no markup may survive")
}

// TestOpenUploads_HostileSVGIsRefused confirms a refused SVG halts the upload with a bad request.
func TestOpenUploads_HostileSVGIsRefused(t *testing.T) {

	hostile := []string{
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><script>alert(1)</script></svg>`,
		`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1 1"><image href="http://169.254.169.254/"/></svg>`,
		`<?xml version="1.0"?><!DOCTYPE svg [<!ENTITY a "aa">]><svg xmlns="http://www.w3.org/2000/svg"><text>&a;</text></svg>`,
	}

	for _, document := range hostile {

		header := svgUploadHeader(t, "evil.svg", []byte(document))
		uploads, err := openUploads(context.Background(), []*multipart.FileHeader{header}, "image/*")

		require.Error(t, err, document)
		require.Nil(t, uploads)
		require.Equal(t, http.StatusBadRequest, derp.ErrorCode(err), document)
	}
}

// TestOpenUploads_SVGHonorsTheAcceptList confirms a step that does not take SVG does not take it.
func TestOpenUploads_SVGHonorsTheAcceptList(t *testing.T) {

	header := svgUploadHeader(t, "logo.svg", []byte(testSVG))

	_, err := openUploads(context.Background(), []*multipart.FileHeader{header}, "audio/*")
	require.Error(t, err)
}

// TestOpenUploads_OtherImagesKeepTheirName confirms that only SVG is converted.
func TestOpenUploads_OtherImagesKeepTheirName(t *testing.T) {

	var pngBytes bytes.Buffer
	require.NoError(t, pngcodec.Encode(&pngBytes, image.NewRGBA(image.Rect(0, 0, 2, 2))))

	header := svgUploadHeader(t, "photo.png", pngBytes.Bytes())
	uploads, err := openUploads(context.Background(), []*multipart.FileHeader{header}, "image/*")
	require.NoError(t, err)
	defer closeUploads(uploads)

	require.Equal(t, "photo.png", uploads[0].filename)
	require.Equal(t, "image/png", uploads[0].contentType)
}
