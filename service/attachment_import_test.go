package service

import (
	"bytes"
	"image"
	"image/png"
	"io"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

const importedSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20"><rect width="40" height="20" fill="#f00"/></svg>`

// An imported SVG is stored as the PNG drawn from it, and the record describes that PNG.
func TestImportedFile_DrawsAnSVGAsAPNG(t *testing.T) {

	attachment := model.Attachment{Original: "logo.svg", ContentType: "text/xml"}

	file, err := importedFile(&attachment, bytes.NewBufferString(importedSVG))
	require.NoError(t, err)

	stored, err := io.ReadAll(file)
	require.NoError(t, err)

	config, err := png.DecodeConfig(bytes.NewReader(stored))
	require.NoError(t, err, "the stored file is a PNG")
	require.NotContains(t, string(stored), "<svg")

	require.Equal(t, "image/png", attachment.ContentType)
	require.Equal(t, "logo.png", attachment.Original)
	require.Equal(t, config.Width, attachment.Width)
	require.Equal(t, config.Height, attachment.Height)
	require.Positive(t, attachment.Width)
}

// An SVG the renderer refuses fails the import instead of being stored as it came.
func TestImportedFile_RefusesAnUnsafeSVG(t *testing.T) {

	attachment := model.Attachment{Original: "bad.svg"}
	hostile := `<svg xmlns="http://www.w3.org/2000/svg"><image href="http://169.254.169.254/x.png"/></svg>`

	file, err := importedFile(&attachment, bytes.NewBufferString(hostile))

	require.Error(t, err)
	require.Nil(t, file)
}

// Other files pass through untouched and keep their sniffed type.
func TestImportedFile_LeavesOtherFilesAlone(t *testing.T) {

	var original bytes.Buffer
	require.NoError(t, png.Encode(&original, image.NewNRGBA(image.Rect(0, 0, 3, 3))))
	want := bytes.Clone(original.Bytes())

	attachment := model.Attachment{Original: "dot.png"}

	file, err := importedFile(&attachment, &original)
	require.NoError(t, err)

	stored, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, want, stored)
	require.Equal(t, "image/png", attachment.ContentType)
	require.Equal(t, "dot.png", attachment.Original)
}
