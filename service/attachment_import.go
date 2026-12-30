package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/svgraster"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/remote"
	"github.com/benpate/remote/options"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// ErrAttachmentSkipped marks an attachment that cannot be imported because of the file itself, such
// as an SVG the renderer refuses.  Retrying will not help, and it says nothing about the other
// attachments of the same item, so the import carries on without it.
var ErrAttachmentSkipped = errors.New("attachment skipped")

// Import is a part of the "Importable" interface, and saves an imported Attachment to the new profile.
func (service *Attachment) Import(session data.Session, record *model.Import, importItem *model.ImportItem, objectID primitive.ObjectID, document []byte) (remoteID primitive.ObjectID, remoteURL string, localID primitive.ObjectID, localURL string, err error) {

	const location = "service.Attachment.Import"

	// Unmarshal the JSON document into a new Attachment
	attachment := model.NewAttachment("", primitive.NilObjectID)
	if err := json.Unmarshal(document, &attachment); err != nil {
		return primitive.NilObjectID, "",
			primitive.NilObjectID, "",
			derp.Wrap(err, location, "Parsing remote document", document)
	}

	// Get mapping IDs
	remoteID = attachment.AttachmentID
	remoteURL = attachment.URL

	attachment.AttachmentID = primitive.NewObjectID()
	attachment.ObjectID = objectID // Use the new parent ID for this record
	localID = attachment.AttachmentID
	// localURL is calculated below

	originalURL := importItem.ImportURL + "/attachments/" + remoteID.Hex() + "/original"

	// Get the original file over HTTP
	var buffer bytes.Buffer
	txn := remote.Get(originalURL).
		With(options.BearerAuth(record.OAuthToken.AccessToken)).
		Result(&buffer)

	if err := txn.Send(); err != nil {
		return primitive.NilObjectID, "",
			primitive.NilObjectID, "",
			derp.Wrap(err, location, "Retrieving original attachment file")
	}

	localURL, err = service.storeImported(session, &attachment, &buffer)

	if err != nil {

		// A refused file is skipped.  Nothing was stored, so there is nothing to undo.
		if errors.Is(err, ErrAttachmentSkipped) {
			return remoteID, remoteURL, primitive.NilObjectID, "", err
		}

		return primitive.NilObjectID, "",
			primitive.NilObjectID, "",
			err
	}

	// A Man, A Plan, A Canal. Panama.
	return remoteID, remoteURL, localID, localURL, nil
}

// storeImported prepares the downloaded file and saves it, and the Attachment record that describes
// it.  The file is prepared first, so a refused file is turned away before the media server or the
// database has been touched.
func (service *Attachment) storeImported(session data.Session, attachment *model.Attachment, buffer *bytes.Buffer) (string, error) {

	const location = "service.Attachment.storeImported"

	// RULE: Sniff the imported file's own bytes to determine its content-type.
	// The remote server wrote both this file and the JSON that describes it, so
	// neither its "contentType" nor its "original" filename is taken at face value.
	// The filename only refines audio-vs-video inside a byte-confirmed container.
	file, err := importedFile(context.Background(), attachment, buffer)

	if err != nil {

		if errors.Is(err, ErrAttachmentSkipped) {
			return "", err
		}

		return "", derp.Wrap(err, location, "Preparing imported attachment file")
	}

	// Save the original file to the mediaserver
	if err := service.mediaServer.Put(attachment.AttachmentID.Hex(), file); err != nil {
		return "", derp.Wrap(err, location, "Umable to save original document")
	}

	// Save the Attachment to the database
	if err := service.Save(session, attachment, "Imported"); err != nil {
		return "", derp.Wrap(err, location, "Saving imported Attachment")
	}

	return attachment.URL, nil
}

// importedFile sniffs the imported bytes, records the result on the attachment, and returns the file to
// store.  An SVG is never kept: it is drawn as a PNG, and the record describes the PNG, the same as
// it would for an uploaded SVG.
func importedFile(ctx context.Context, attachment *model.Attachment, buffer *bytes.Buffer) (io.Reader, error) {

	const location = "service.Attachment.importedFile"

	attachment.ContentType = model.DetectContentType(buffer.Bytes(), attachment.Original)

	if attachment.ContentType != svgraster.ContentType {
		return buffer, nil
	}

	file, filename, width, height, err := svgraster.ConvertUpload(ctx, buffer, attachment.Original)

	if err != nil {

		// Only a document the renderer refused is skipped.  A busy renderer or a spent time budget
		// may well work next time, so those keep failing the import where the user can see them.
		if svgraster.IsRejected(err) {
			return nil, fmt.Errorf("%w: %w", ErrAttachmentSkipped, derp.Wrap(err, location, "Converting imported SVG"))
		}

		return nil, derp.Wrap(err, location, "Converting imported SVG")
	}

	attachment.ContentType = "image/png"
	attachment.Original = filename
	attachment.Width = width
	attachment.Height = height

	return file, nil
}

// UndoImport is a part of the "Importable" interface, and deletes imported Attachment from the database
func (service *Attachment) UndoImport(session data.Session, userID primitive.ObjectID, attachmentID primitive.ObjectID) error {

	const location = "service.Attachment.UndoImport"

	if err := service.HardDeleteByID(session, userID, attachmentID); err != nil {
		return derp.Wrap(err, location, "Deleting attachment", attachmentID)
	}

	// Delete uploaded files from MediaServer
	if err := service.mediaServer.Delete(attachmentID.Hex()); err != nil {
		derp.Report(derp.Wrap(err, "service.Attachment", "Deleting attached files", attachmentID))
		// Fail loudly, but do not stop.
	}

	return nil
}
