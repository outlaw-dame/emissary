package service

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const importedSVG = `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20"><rect width="40" height="20" fill="#f00"/></svg>`

// An imported SVG is stored as the PNG drawn from it, and the record describes that PNG.
func TestImportedFile_DrawsAnSVGAsAPNG(t *testing.T) {

	attachment := model.Attachment{Original: "logo.svg", ContentType: "text/xml"}

	file, err := importedFile(context.Background(), &attachment, bytes.NewBufferString(importedSVG))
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

	file, err := importedFile(context.Background(), &attachment, bytes.NewBufferString(hostile))

	require.Error(t, err)
	require.Nil(t, file)
	require.ErrorIs(t, err, ErrAttachmentSkipped, "a refused file is skipped, not fatal")
}

// A renderer that ran out of time says nothing about the file, so that import fails where the
// user can see it and is not skipped.
func TestImportedFile_DoesNotSkipATransientFailure(t *testing.T) {

	// Forty full-canvas gradient fills take seconds to draw, far past the 100 ms allowed
	var slow strings.Builder
	slow.WriteString(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 1000 1000"><defs><linearGradient id="g">`)
	for index := range 30 {
		fmt.Fprintf(&slow, `<stop offset="%.3f" stop-color="#%06x"/>`, float64(index)/30, index*7919)
	}
	slow.WriteString(`</linearGradient></defs>` + strings.Repeat(`<rect width="1000" height="1000" fill="url(#g)"/>`, 40) + `</svg>`)

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	attachment := model.Attachment{Original: "slow.svg"}
	file, err := importedFile(ctx, &attachment, bytes.NewBufferString(slow.String()))

	require.Error(t, err)
	require.Nil(t, file)
	require.NotErrorIs(t, err, ErrAttachmentSkipped)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

// A refused SVG is turned away before the media server or the database is reached.  The service
// has neither behind it, so touching either would panic and fail this test.
func TestAttachment_StoreImportedSkipsARefusedSVG(t *testing.T) {

	hostile := `<svg xmlns="http://www.w3.org/2000/svg"><image href="http://169.254.169.254/x.png"/></svg>`
	attachment := model.NewAttachment("", primitive.NewObjectID())
	attachment.Original = "a.svg"

	service := &Attachment{}
	localURL, err := service.storeImported(nil, &attachment, bytes.NewBufferString(hostile))

	require.ErrorIs(t, err, ErrAttachmentSkipped)
	require.Empty(t, localURL)
}

// The import loop skips a skipped attachment and stops on any other error.
func TestSettleAttachment(t *testing.T) {

	skipped, err := settleAttachment(nil, "https://old.example/attachments/1")
	require.False(t, skipped)
	require.NoError(t, err)

	refused := fmt.Errorf("converting: %w", ErrAttachmentSkipped)
	skipped, err = settleAttachment(refused, "https://old.example/attachments/2")
	require.True(t, skipped)
	require.NoError(t, err)

	broken := errors.New("database is down")
	skipped, err = settleAttachment(broken, "https://old.example/attachments/3")
	require.False(t, skipped)
	require.ErrorIs(t, err, broken)
}

// Other files pass through untouched and keep their sniffed type.
func TestImportedFile_LeavesOtherFilesAlone(t *testing.T) {

	var original bytes.Buffer
	require.NoError(t, png.Encode(&original, image.NewNRGBA(image.Rect(0, 0, 3, 3))))
	want := bytes.Clone(original.Bytes())

	attachment := model.Attachment{Original: "dot.png"}

	file, err := importedFile(context.Background(), &attachment, &original)
	require.NoError(t, err)

	stored, err := io.ReadAll(file)
	require.NoError(t, err)
	require.Equal(t, want, stored)
	require.Equal(t, "image/png", attachment.ContentType)
	require.Equal(t, "dot.png", attachment.Original)
}
