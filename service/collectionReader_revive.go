package service

import (
	"net/http"
	"time"

	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/vocab"
	"github.com/rs/zerolog/log"
)

// Bounds on the look at accounts marked gone
const (
	collectionReaderReviveEvery = 24 * time.Hour // The least time between two looks at one gone account
	collectionReaderReviveMax   = 5              // Accounts looked at in one Index cycle
)

// reviveGone looks again at a few accounts whose profiles are marked gone (a 410, or three 404s in a row).  A gone
// account drops out of every Collection's member list, so the reader never reads it again, and without this the
// mark would stay until some other feature happened to refresh the profile.  Each cycle takes the accounts that
// have gone longest without a look, at most collectionReaderReviveMax, each at most once a day.  An account that
// answers with its own actor document gets its profile refreshed from it, which clears the mark and puts it back
// on the lists that name it.  The account's CollectionMember row, which a 410 marked gone, is deleted so the next
// cycle makes a fresh one and the account is read again.  A 404 or 410 counts as one more miss and puts it at the back of the line.  Any
// other failure says nothing about the account, but the look still counts: it is stamped after it, whatever the outcome, so
// five accounts that keep timing out do not hold the front of the line and starve the rest.  An account whose
// document says it withdrew (moved, opted out, suspended) is refreshed, so the lists follow, but is not counted
// as brought back.
//
// It is housekeeping: nothing here fails the cycle, and what went wrong is reported.  It returns how many
// accounts it brought back.
func (service *CollectionReader) reviveGone(session data.Session, now int64) int {

	const location = "service.CollectionReader.reviveGone"

	before := now - int64(collectionReaderReviveEvery/time.Second)
	actorIDs, err := queries.RemoteProfileGoneActors(session.Context(), session.Collection("RemoteProfile"), before, collectionReaderReviveMax)

	if err != nil {
		derp.Report(derp.Wrap(err, location, "Finding gone accounts"))
		return 0
	}

	revived := 0

	for _, actorID := range actorIDs {

		if session.Context().Err() != nil {
			break
		}

		answered, withdrew := service.reviveOne(session, actorID)

		if !answered {

			// Whatever came of the request, this account has had its turn for the day
			if err := queries.RemoteProfileMarkLooked(session.Context(), session.Collection("RemoteProfile"), actorID, now); err != nil {
				derp.Report(derp.Wrap(err, location, "Recording a look", actorID))
			}

			continue
		}

		if !withdrew {
			revived++
		}
	}

	return revived
}

// reviveOne asks one gone account for its own actor document and refreshes the stored profile from it.  It
// returns whether the account answered with itself, and whether that document says it no longer wants to be
// carried.
func (service *CollectionReader) reviveOne(session data.Session, actorID string) (answered bool, withdrew bool) {

	const location = "service.CollectionReader.reviveOne"

	if !service.isReadableActorID(actorID) {
		return false, false
	}

	actor, err := service.loadDocument(actorID)

	if err != nil {
		service.markMissing(session, actorID, derp.ErrorCode(err))
		return false, false
	}

	// A Tombstone is how the client stack reports a 410
	if actor.Type() == vocab.ObjectTypeTombstone {
		service.markMissing(session, actorID, http.StatusGone)
		return false, false
	}

	// The document has to be the account itself, as it does for a read
	if !actor.IsActor() || (actor.ID() != actorID) {
		return false, false
	}

	withdrew = actorWithdrew(actor)

	// The read that met the 410 marked the account's row gone, and a gone row is never read.  When the account
	// is wanted again the row goes, and the next cycle makes a fresh one that is due at once.  It goes before the
	// profile is refreshed: if it cannot be deleted the account is still marked gone, and tomorrow's look tries again.
	if !withdrew {
		if err := queries.CollectionMemberDelete(session.Context(), service.collection(session), actorID); err != nil {
			derp.Report(derp.Wrap(err, location, "Clearing the gone row", actorID))
			return false, false
		}
	}

	if _, err := service.remoteProfileService.RefreshFromActor(session, actor, nil); err != nil {
		derp.Report(derp.Wrap(err, location, "Refreshing the profile", actorID))
		return false, false
	}

	if withdrew {
		return true, true
	}

	log.Debug().Str("location", location).Msg("A gone account answered again")
	return true, false
}
