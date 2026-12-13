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
// on the lists that name it.  A 404 or 410 counts as one more miss and puts it at the back of the line.  Any
// other failure says nothing about the account and changes nothing, so it comes round again on a later cycle.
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

		if !isReadableActorID(actorID) {
			continue
		}

		actor, err := service.loadDocument(actorID)

		if err != nil {
			service.markMissing(session, actorID, derp.ErrorCode(err))
			continue
		}

		// A Tombstone is how the client stack reports a 410
		if actor.Type() == vocab.ObjectTypeTombstone {
			service.markMissing(session, actorID, http.StatusGone)
			continue
		}

		// The document has to be the account itself, as it does for a read
		if !actor.IsActor() || (actor.ID() != actorID) {
			continue
		}

		if _, err := service.remoteProfileService.RefreshFromActor(session, actor, nil); err != nil {
			derp.Report(derp.Wrap(err, location, "Refreshing the profile", actorID))
			continue
		}

		log.Debug().Str("location", location).Msg("A gone account answered again")
		revived++
	}

	return revived
}
