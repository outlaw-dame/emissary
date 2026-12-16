package mastodon

import (
	"strconv"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
)

const filterMaxRounds = 4 // Most batches read while looking for enough posts that pass a filter

// statusFilter returns a test for the profile and timeline filters clients ask for.
// A reply to the owner's own post stays in, so that a thread isn't split from its first post.
func statusFilter(excludeReplies bool, onlyMedia bool, ownerID string) func(object.Status) bool {

	return func(status object.Status) bool {

		if onlyMedia && len(status.MediaAttachments) == 0 {
			return false
		}

		if excludeReplies && status.InReplyToID != "" && status.InReplyToAccountID != ownerID {
			return false
		}

		return true
	}
}

// streamPageInfo builds the paging cursors for a page of posts that was read by createDate.  next is the
// createDate that the next page starts below, and 0 means there is no next page.  The prev cursor comes
// from the newest post on the page, so a page with no posts has none.
func streamPageInfo(streams []model.Stream, next int64) toot.PageInfo {

	result := toot.PageInfo{}

	if len(streams) > 0 {
		result.MinID = strconv.FormatInt(streams[0].CreateDate, 10)
	}

	if next > 0 {
		result.MaxID = strconv.FormatInt(next, 10)
	}

	return result
}

// collectFiltered reads batches of posts, newest first, until it has limit that pass keep or runs out.
// fetch returns one batch created before the given time (0 means no bound); kept posts come back with their statuses.
//
// It looks for one post past the limit.  The third value is the createDate that the next page starts
// below, or 0 when nothing older is left, so the caller only offers a next page when there is something on it.
//
// When the round cap ends the search first, the cursor is where the search stopped, not the last post
// kept.  A restrictive filter can read several full batches without keeping a single post, and a cursor
// based on kept posts would leave the client with no way to continue.  One more read checks that older
// posts exist, so the page that follows is never empty.
//
// Cursors are bare create dates and a read takes posts strictly before one.  Posts that share the extra
// post's date are moved to the next page (see trimPage).  Posts that share a date across the edge of
// two reads inside one call are still skipped.  That needs posts created in the same millisecond to fall on
// a read boundary, and fixing it takes a cursor that is more than a date.
func collectFiltered(limit int, fetch func(before int64) ([]model.Stream, error), convert func([]model.Stream) []object.Status, keep func(object.Status) bool) ([]model.Stream, []object.Status, int64, error) {

	streams := []model.Stream{}
	statuses := []object.Status{}

	if limit < 1 {
		return streams, statuses, 0, nil
	}

	before := int64(0)
	next := int64(0)
	wanted := limit + 1

	for round := 0; round < filterMaxRounds && len(statuses) < wanted; round++ {

		// Read the next batch of older posts
		batch, err := fetch(before)

		if err != nil {
			return nil, nil, 0, err
		}

		if len(batch) == 0 {
			break
		}

		// Keep the posts that pass, until there are enough
		converted := convert(batch)

		for index := range batch {

			if len(statuses) >= wanted {
				break
			}

			if keep(converted[index]) {
				streams = append(streams, batch[index])
				statuses = append(statuses, converted[index])
			}
		}

		// A short batch means there is nothing older to read
		if len(batch) < limit {
			break
		}

		before = batch[len(batch)-1].CreateDate

		// Out of rounds with a full batch behind us: the search stopped, the posts did not.
		// Look once more, so that a page is only promised when it has something on it.
		if round == filterMaxRounds-1 && len(statuses) < wanted {

			older, err := fetch(before)

			if err != nil {
				return nil, nil, 0, err
			}

			if len(older) > 0 {
				next = before
			}
		}
	}

	if len(statuses) > limit {

		// Posts that share the extra post's time would be skipped by a cursor taken below them (see trimPage)
		end := limit

		for end > 0 && streams[end-1].CreateDate == streams[limit].CreateDate {
			end--
		}

		if end == 0 {
			end = limit
		}

		streams, statuses = streams[:end], statuses[:end]
		next = streams[end-1].CreateDate
	}

	return streams, statuses, next, nil
}
