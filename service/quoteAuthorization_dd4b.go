package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/rs/zerolog/log"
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

// announceBindsTo returns TRUE when a fetched Announce is really the quote the signed sender made: it is on the
// sender's own origin, names the sender as its actor, and its object is the quoted post.  The Announce is read
// from whatever server its id points at, so none of this can be assumed from the document alone.
func announceBindsTo(announce streams.Document, signedActorID string, quotedID string) bool {

	if (signedActorID == "") || (quotedID == "") {
		return false
	}

	return sameOrigin(announce.ID(), signedActorID) &&
		(announce.ActorID() == signedActorID) &&
		(announce.Object().ID() == quotedID)
}

// ReceiveQuoteAnnounce decides an FEP-dd4b quote of a local Stream: an Announce with commentary.  FEP-dd4b's
// consent is the quoted author's `shares` collection, so the Announce is recorded there only when the Stream's
// policy approves the quoter (the same rule as a FEP-044f QuoteRequest, `Decide`), and is then listed with the
// Stream's quotes, counted, and notified once (QUOTE).  A refused quote is recorded nowhere, so a remote
// dd4b consumer that reads the collection sees no consent.  It returns TRUE when the quoted object is a local
// Stream of this User, whatever was decided, so the caller records nothing more for it.
//
// `signedActorID` is the actor whose signature the inbox verified.  The quoter is that actor and nobody the
// fetched Announce names: an Announce that is not on the sender's origin, names another actor, or quotes
// another post is dropped, so the sender's own block and mute rules, which the inbox applied to them, cannot be
// sidestepped by a document that names someone else.
func (service *QuoteAuthorization) ReceiveQuoteAnnounce(session data.Session, user *model.User, signedActorID string, announce streams.Document, quoted streams.Document) (bool, error) {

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

	if !announceBindsTo(announce, signedActorID, quoted.ID()) {
		log.Debug().Str("location", location).Str("announce", announce.ID()).Str("actor", signedActorID).Msg("Dropping a quote Announce that does not match its sender or its object")
		return true, nil
	}

	approved, err := service.Decide(session, &stream, signedActorID)

	if err != nil {
		return true, derp.Wrap(err, location, "Deciding dd4b quote", stream.StreamID)
	}

	if !approved {
		return true, nil
	}

	authorization, err := service.Grant(session, user, &stream, announce, signedActorID, "", model.QuoteKindFEP_dd4b)

	if err != nil {
		return true, derp.Wrap(err, location, "Recording dd4b quote", stream.StreamID)
	}

	if err := service.streamService.AddResponseCollectionItem(session, stream.ActivityPubURL(), vocab.ActivityTypeAnnounce, announce.ID()); err != nil {
		return true, derp.Wrap(err, location, "Recording the Announce in shares", stream.StreamID)
	}

	// A failed notification does not undo the consent, but the task is retried until it is sent
	if err := service.notifyOnce(session, user, &authorization, announce, announce, &stream); err != nil {
		return true, derp.Wrap(err, location, "Notifying the quoted author", user.UserID)
	}

	return true, nil
}
