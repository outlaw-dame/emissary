package service

import (
	"bytes"
	"context"
	"encoding/json"
	"io"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/svgraster"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/remote"
	"github.com/benpate/remote/options"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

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

	// RULE: Sniff the imported file's own bytes to determine its content-type.
	// The remote server wrote both this file and the JSON that describes it, so
	// neither its "contentType" nor its "original" filename is taken at face value.
	// The filename only refines audio-vs-video inside a byte-confirmed container.
	file, err := importedFile(&attachment, &buffer)

	if err != nil {
		return primitive.NilObjectID, "",
			primitive.NilObjectID, "",
			derp.Wrap(err, location, "Preparing imported attachment file")
	}

	// Save the original file to the mediaserver
	if err := service.mediaServer.Put(localID.Hex(), file); err != nil {
		return primitive.NilObjectID, "",
			primitive.NilObjectID, "",
			derp.Wrap(err, location, "Umable to save original document")
	}

	// Save the Attachment to the database
	if err := service.Save(session, &attachment, "Imported"); err != nil {
		return primitive.NilObjectID, "",
			primitive.NilObjectID, "",
			derp.Wrap(err, location, "Saving imported Attachment")
	}

	localURL = attachment.URL

	// A Man, A Plan, A Canal. Panama.
	return remoteID, remoteURL, localID, localURL, nil
}

// importedFile sniffs the imported bytes, records the result on the attachment, and returns the file to
// store.  An SVG is never kept: it is drawn as a PNG, and the record describes the PNG, the same as
// it would for an uploaded SVG.
func importedFile(attachment *model.Attachment, buffer *bytes.Buffer) (io.Reader, error) {

	const location = "service.Attachment.importedFile"

	attachment.ContentType = model.DetectContentType(buffer.Bytes(), attachment.Original)

	if attachment.ContentType != svgraster.ContentType {
		return buffer, nil
	}

	file, filename, width, height, err := svgraster.ConvertUpload(context.Background(), buffer, attachment.Original)

	if err != nil {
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
