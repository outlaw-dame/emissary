package mastodon

import (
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

// streamPageInfo builds the paging cursors for a page of posts that was read by createDate
func streamPageInfo(streams []model.Stream, hasMore bool) toot.PageInfo {

	dates := make([]int64, len(streams))

	for index, stream := range streams {
		dates[index] = stream.CreateDate
	}

	return datePageInfo(dates, hasMore)
}

// collectFiltered reads batches of posts, newest first, until it has limit that pass keep or runs out.
// fetch returns one batch created before the given time (0 means no bound); kept posts come back with their statuses.
//
// It looks for one post past the limit, and the third value is TRUE when it found one, so the caller only
// offers a next page when there is something on it.  When the round cap ends the search while batches are
// still coming back full, older posts may exist, so that also counts as more.
func collectFiltered(limit int, fetch func(before int64) ([]model.Stream, error), convert func([]model.Stream) []object.Status, keep func(object.Status) bool) ([]model.Stream, []object.Status, bool, error) {

	streams := []model.Stream{}
	statuses := []object.Status{}
	before := int64(0)
	more := false
	wanted := limit + 1

	for round := 0; round < filterMaxRounds && len(statuses) < wanted; round++ {

		// Read the next batch of older posts
		batch, err := fetch(before)

		if err != nil {
			return nil, nil, false, err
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

		// Out of rounds with a full batch behind us: the search stopped, the posts did not
		if round == filterMaxRounds-1 && len(statuses) < wanted {
			more = true
		}
	}

	if len(statuses) > limit {
		streams, statuses, more = streams[:limit], statuses[:limit], true
	}

	return streams, statuses, more, nil
}
