package service

import (
	"time"

	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/rs/zerolog/log"
)

// Bounds on the check that stored posts still exist
const (
	collectionReaderRecheckEvery    = 6 * time.Hour    // The least time between two checks of one post
	collectionReaderRecheckMax      = 100              // Posts looked at in one Index cycle; the rest wait their turn
	collectionReaderRecheckBudget   = 45 * time.Second // The longest one cycle spends on the check, so it cannot use up the Index task's time (two minutes)
	collectionReaderRecheckFailures = 3                // Failed fetches in a row that end a cycle's checks, so a server that is down is not asked again and again
)

// recheckPosts looks again at some of the posts that saved Collections brought, to see that each still exists and
// is still public, and takes a post off every feed when its author deleted it or made it private.  A saver does
// not follow the author, so no Delete ever reaches them, and without this a post lives until the retention purge.
//
// Each cycle takes the posts that have gone longest without a check (a post never checked goes first, so a new
// one is looked at within a cycle or two), at most collectionReaderRecheckMax of them, each at most once per
// collectionReaderRecheckEvery.  A 404 or 410, a Tombstone, or a document that is no longer addressed to the
// public takes the post off.  A refusal (401, 403) or any other failure leaves it, since the server may only be
// unwell, and it is looked at again on its next turn.  A 429 ends the cycle's checks at once, and so does running
// past collectionReaderRecheckBudget or the end of the session.  The documents are
// read as the application, through the same client the reader uses, so what the client cached may be served
// until its cache expires.
//
// It is housekeeping: nothing here fails the cycle, and what went wrong is reported.  It returns how many posts it
// looked at and how many it took off.
func (service *CollectionReader) recheckPosts(session data.Session, now int64) (int, int) {

	const location = "service.CollectionReader.recheckPosts"

	newsFeed := session.Collection("NewsFeed")
	cutoff := now - int64(collectionReaderRecheckEvery/time.Second)

	checked := 0
	withdrawn := 0
	failures := 0
	started := time.Now()

	for checked < collectionReaderRecheckMax {

		if (time.Since(started) >= collectionReaderRecheckBudget) || (session.Context().Err() != nil) {
			break
		}

		url, err := queries.NewsFeedNextCollectionCheck(session.Context(), newsFeed, cutoff)

		if err != nil {
			derp.Report(derp.Wrap(err, location, "Finding a post to check"))
			break
		}

		// Everything has been looked at lately
		if url == "" {
			break
		}

		checked++
		exists, err := service.postStillShown(url)

		if err != nil {

			// The host is throttling, which every other post on it would meet too
			if isTooMany, _ := derp.IsTooManyRequests(err); isTooMany {
				break
			}

			failures++
			log.Debug().Str("location", location).Int("code", derp.ErrorCode(err)).Msg("Could not check a stored post")

		} else {
			failures = 0
		}

		if (err == nil) && !exists {

			removed, err := queries.NewsFeedDeleteCollectionPost(session.Context(), newsFeed, url, service.now().UnixMilli())

			if err != nil {
				derp.Report(derp.Wrap(err, location, "Removing a post", url))
				break
			}

			withdrawn += int(removed)
			continue
		}

		// Whatever the answer, the post has had its turn: a post that cannot be reached is not asked for again
		// until the others have been
		if err := queries.NewsFeedMarkCollectionChecked(session.Context(), newsFeed, url, now); err != nil {
			derp.Report(derp.Wrap(err, location, "Recording a check", url))
			break
		}

		if failures >= collectionReaderRecheckFailures {
			break
		}
	}

	return checked, withdrawn
}

// postStillShown returns FALSE when a stored post's author deleted it or made it private since it was stored.  Any
// failure to find out, other than a 404 or 410, is returned and decides nothing.
func (service *CollectionReader) postStillShown(url string) (bool, error) {

	document, err := service.loadDocument(url)

	if err != nil {

		if derp.IsNotFound(err) || derp.IsGone(err) {
			return false, nil
		}

		return true, derp.Wrap(err, "service.CollectionReader.postStillShown", "Loading post", url)
	}

	// A Tombstone (which is what the client stack turns a 410 into) is addressed to no one, so it is not public
	return isAddressedToPublic(document), nil
}
