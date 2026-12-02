package model

import (
	"strings"
	"time"
	"unicode/utf8"

	"github.com/benpate/derp"
	"github.com/benpate/rosetta/sliceof"
)

// Poll limits.  These are what the Mastodon API advertises (instance configuration) and what the web
// form and the API enforce, so a client that reads them never builds a poll the server refuses.
// They match Mastodon's defaults.
const (
	// PollMinOptions is the fewest choices a poll may offer
	PollMinOptions = 2

	// PollMaxOptions is the most choices a poll may offer
	PollMaxOptions = 4

	// PollMaxOptionLength is the most characters (not bytes) in one choice
	PollMaxOptionLength = 50

	// PollMinExpiration is the shortest a poll may run, in seconds
	PollMinExpiration = 5 * 60

	// PollMaxExpiration is the longest a poll may run, in seconds (one month)
	PollMaxExpiration = 2629746
)

// StreamPoll is a poll attached to a Stream (a Note), published to ActivityPub as a Question.
//
// It holds only what the author chose.  The votes live in the PollVote collection, one ballot per
// voter, and every count is tallied from there (see PollTally), so no counter on the Stream can
// drift or be overwritten by a Stream.Save that loaded an older copy.
type StreamPoll struct {
	Options    sliceof.String `json:"options,omitempty"    bson:"options,omitempty"`    // The choices, in order.  A vote names a choice by its index.
	Multiple   bool           `json:"multiple,omitempty"   bson:"multiple,omitempty"`   // TRUE if a voter may choose more than one option (ActivityPub anyOf)
	HideTotals bool           `json:"hideTotals,omitempty" bson:"hideTotals,omitempty"` // TRUE if the counts are hidden from everyone but the author until the poll closes
	EndDate    int64          `json:"endDate,omitempty"    bson:"endDate,omitempty"`    // Unix epoch SECONDS when voting ends
	ClosedDate int64          `json:"closedDate,omitempty" bson:"closedDate,omitempty"` // Unix epoch SECONDS when the close task ran.  Written once, by a conditional update (see queries.PollClaimClose)
}

// NewStreamPoll validates a poll as a client or form described it, and returns it with its end date
// set `expiresIn` seconds after `now`.  Every choice is trimmed; an empty, overlong, or repeated
// choice is refused, as Mastodon refuses it, rather than quietly dropped.
func NewStreamPoll(options []string, expiresIn int, multiple bool, hideTotals bool, now time.Time) (StreamPoll, error) {

	const location = "model.NewStreamPoll"

	cleaned := make(sliceof.String, 0, len(options))

	for _, option := range options {

		option = strings.TrimSpace(option)

		if option == "" {
			return StreamPoll{}, derp.BadRequest(location, "Poll choices cannot be blank")
		}

		if utf8.RuneCountInString(option) > PollMaxOptionLength {
			return StreamPoll{}, derp.BadRequest(location, "Poll choices can be at most 50 characters long")
		}

		for _, existing := range cleaned {
			if strings.EqualFold(existing, option) {
				return StreamPoll{}, derp.BadRequest(location, "Poll choices must all be different")
			}
		}

		cleaned = append(cleaned, option)
	}

	if len(cleaned) < PollMinOptions {
		return StreamPoll{}, derp.BadRequest(location, "A poll needs at least 2 choices")
	}

	if len(cleaned) > PollMaxOptions {
		return StreamPoll{}, derp.BadRequest(location, "A poll can have at most 4 choices")
	}

	if expiresIn < PollMinExpiration {
		return StreamPoll{}, derp.BadRequest(location, "A poll must run for at least 5 minutes")
	}

	if expiresIn > PollMaxExpiration {
		return StreamPoll{}, derp.BadRequest(location, "A poll can run for at most one month")
	}

	return StreamPoll{
		Options:    cleaned,
		Multiple:   multiple,
		HideTotals: hideTotals,
		EndDate:    now.Unix() + int64(expiresIn),
	}, nil
}

// IsZero returns TRUE if there is no poll here.  The BSON and JSON encoders call it, so a Stream with
// no poll stores and serves no "poll" key at all.
func (poll StreamPoll) IsZero() bool {
	return poll.IsEmpty()
}

// IsEmpty returns TRUE if there is no poll here
func (poll StreamPoll) IsEmpty() bool {
	return len(poll.Options) == 0
}

// NotEmpty returns TRUE if there is a poll here
func (poll StreamPoll) NotEmpty() bool {
	return len(poll.Options) > 0
}

// IsExpired returns TRUE once voting has ended.  A poll whose close task already ran is expired
// whatever its end date says, so an edit can never re-open one that has notified its voters.
func (poll StreamPoll) IsExpired(now time.Time) bool {

	if poll.IsEmpty() {
		return false
	}

	if poll.ClosedDate > 0 {
		return true
	}

	return (poll.EndDate > 0) && (now.Unix() >= poll.EndDate)
}

// EndTime returns the moment voting ends, or the zero time when the poll has no end
func (poll StreamPoll) EndTime() time.Time {

	if poll.EndDate <= 0 {
		return time.Time{}
	}

	return time.Unix(poll.EndDate, 0).UTC()
}

// SameChoices returns TRUE if two polls offer the same choices in the same order with the same
// single/multiple rule.  Mastodon keeps the votes on an edited poll only when this holds.
func (poll StreamPoll) SameChoices(other StreamPoll) bool {

	if poll.Multiple != other.Multiple {
		return false
	}

	if len(poll.Options) != len(other.Options) {
		return false
	}

	for index := range poll.Options {
		if poll.Options[index] != other.Options[index] {
			return false
		}
	}

	return true
}

// OptionIndex returns the index of the choice with this exact name, as ActivityPub votes name it,
// and FALSE when no choice matches.
func (poll StreamPoll) OptionIndex(name string) (int, bool) {

	for index, option := range poll.Options {
		if option == name {
			return index, true
		}
	}

	return -1, false
}

// ShowTotals returns TRUE if a viewer may see the counts: always once voting ends, and before then
// unless the author hid them.  The author always sees them (see PollView), which is where Emissary
// differs from Mastodon, whose authors are kept in the dark too.
func (poll StreamPoll) ShowTotals(now time.Time, isAuthor bool) bool {
	return isAuthor || !poll.HideTotals || poll.IsExpired(now)
}

// ValidateChoices checks one ballot against this poll: at least one choice, every choice a real
// option, no choice twice, and only one choice on a single-choice poll.
func (poll StreamPoll) ValidateChoices(choices []int) error {

	const location = "model.StreamPoll.ValidateChoices"

	if len(choices) == 0 {
		return derp.BadRequest(location, "Choose at least one option")
	}

	if !poll.Multiple && (len(choices) > 1) {
		return derp.BadRequest(location, "This poll allows only one choice")
	}

	seen := make(map[int]bool, len(choices))

	for _, choice := range choices {

		if (choice < 0) || (choice >= len(poll.Options)) {
			return derp.BadRequest(location, "Unrecognized poll choice")
		}

		if seen[choice] {
			return derp.BadRequest(location, "Each choice may be chosen only once")
		}

		seen[choice] = true
	}

	return nil
}
