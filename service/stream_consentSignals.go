package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
)

// applyConsentSignals adds a User's post's consent signals to its object document (FEP-268d searchableBy,
// FEP-5e53 xRobotsTag and SPC), computed when the document is rendered and never stored.  Only a User's
// own posts carry them (model.StreamIsOutboxContent); a website page is left as it was.  An author who
// cannot be loaded fails closed (model.StreamConsentSignalsJSONLD).
func (service *Stream) applyConsentSignals(session data.Session, stream *model.Stream, result mapof.Any) {

	if !model.StreamIsOutboxContent(stream) {
		return
	}

	var author *model.User

	if authorID := stream.AttributedTo.UserID; !authorID.IsZero() {

		loaded := model.NewUser()

		if err := service.userService.LoadByID(session, authorID, &loaded); err == nil {
			author = &loaded
		} else if !derp.IsNotFound(err) {
			derp.Report(derp.Wrap(err, "service.Stream.applyConsentSignals", "Loading author", stream.StreamID, authorID))
		}
	}

	model.ApplyConsentSignals(result, model.StreamConsentSignalsJSONLD(stream, author))
}
