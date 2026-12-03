package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
)

// IsQuoteAnnounce returns TRUE when an activity is an FEP-dd4b quote post: an Announce that carries commentary
// of its own (`content`), or answers another post (`inReplyTo`).  A bare Announce is a boost.
func IsQuoteAnnounce(activity streams.Document) bool {

	if activity.Type() != vocab.ActivityTypeAnnounce {
		return false
	}

	if activity.InReplyTo().ID() != "" {
		return true
	}

	return plainText(activity.Content()) != ""
}

// ReceiveQuoteAnnounce decides an FEP-dd4b quote of a local Stream: an Announce with commentary.  FEP-dd4b's
// consent is the quoted author's `shares` collection, so the Announce is recorded there only when the Stream's
// policy approves the quoter (the same rule as a FEP-044f QuoteRequest, `Decide`), and is then listed with the
// Stream's quotes, counted, and notified once (QUOTE).  A refused quote is recorded nowhere, so a remote
// dd4b consumer that reads the collection sees no consent.  It returns TRUE when the quoted object is a local
// Stream of this User, whatever was decided, so the caller records nothing more for it.
func (service *QuoteAuthorization) ReceiveQuoteAnnounce(session data.Session, user *model.User, announce streams.Document, quoted streams.Document) (bool, error) {

	const location = "service.QuoteAuthorization.ReceiveQuoteAnnounce"

	stream := model.NewStream()

	if err := service.streamService.LoadByURL(session, quoted.ID(), &stream); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, derp.Wrap(err, location, "Loading quoted Stream", quoted.ID())
	}

	if stream.AttributedTo.UserID != user.UserID {
		return false, nil
	}

	quoterActorID := announce.ActorID()

	approved, err := service.Decide(session, &stream, quoterActorID)

	if err != nil {
		return true, derp.Wrap(err, location, "Deciding dd4b quote", stream.StreamID)
	}

	if !approved {
		return true, nil
	}

	_, inserted, err := service.Grant(session, user, &stream, announce.ID(), quoterActorID, "", model.QuoteKindFEP_dd4b)

	if err != nil {
		return true, derp.Wrap(err, location, "Recording dd4b quote", stream.StreamID)
	}

	if err := service.streamService.AddResponseCollectionItem(session, stream.ActivityPubURL(), vocab.ActivityTypeAnnounce, announce.ID()); err != nil {
		return true, derp.Wrap(err, location, "Recording the Announce in shares", stream.StreamID)
	}

	if inserted {
		if err := service.notificationService.NotifyQuote(session, user, announce, announce, &stream); err != nil {
			derp.Report(derp.Wrap(err, location, "Notifying the quoted author", user.UserID))
		}
	}

	return true, nil
}
