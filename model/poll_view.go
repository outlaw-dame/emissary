package model

import (
	"slices"
	"time"

	"github.com/benpate/toot/object"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// PollView is what one viewer may see of a local poll: the web templates draw it, and the Mastodon
// API serializes it (see Toot).  It already applies every visibility rule, so neither has to.
type PollView struct {
	Options     []PollViewOption // The choices, in order
	Multiple    bool             // TRUE if a voter may choose more than one
	Expired     bool             // TRUE once voting has ended
	EndTime     time.Time        // When voting ends (zero when it never does)
	VotersCount int              // How many people voted
	VotesCount  int              // How many votes were cast (more than VotersCount on a multiple-choice poll)
	ShowTotals  bool             // TRUE if this viewer may see each option's count
	OnlyAuthor  bool             // TRUE if this viewer sees counts that everyone else cannot yet see (the author of a poll with hidden totals)
	IsAuthor    bool             // TRUE if this viewer wrote the poll
	Voted       bool             // TRUE if this viewer has a ballot.  The author counts as having voted, as in Mastodon.
	CanVote     bool             // TRUE if this viewer may vote now: signed in, not the author, no ballot yet, poll open
	SignedIn    bool             // TRUE if the viewer is a signed-in User
}

// PollViewOption is one choice as one viewer sees it
type PollViewOption struct {
	Index   int    // Position of this choice, which is what a vote names
	Title   string // The choice's text
	Votes   int    // Its votes, or zero when the viewer may not see counts
	Percent int    // Its share of the voters, rounded, or zero when the viewer may not see counts
	Chosen  bool   // TRUE if this viewer chose it
	Leading bool   // TRUE if no other choice has more votes (and it has at least one), once counts are visible
}

// NewPollView builds what one viewer (zero userID for anyone not signed in) may see of a Stream's
// poll, given its tally and the viewer's own choices.
func NewPollView(stream *Stream, tally PollTally, userID primitive.ObjectID, ownChoices []int, now time.Time) PollView {
	return newPollView(stream.Poll, tally, stream.IsAuthor(userID), !userID.IsZero(), ownChoices, now)
}

// NewRemotePollView builds what one viewer may see of a poll that is a Question stored as an Object
// or read from another server, as a poll in a direct message is.  The counts are the ones the Question
// reports, which is also what the Mastodon API shows for it.  `hideTotals` is the author's choice to
// hide them until the poll closes (only a Question this server stores itself carries one).
func NewRemotePollView(poll RemotePoll, hideTotals bool, isAuthor bool, signedIn bool, ownChoices []int, now time.Time) PollView {

	tally := PollTally{
		Counts: poll.Counts,
		Voters: poll.Voters(),
	}

	return newPollView(poll.StreamPoll(hideTotals, now), tally, isAuthor, signedIn, ownChoices, now)
}

// newPollView is the one place that applies the visibility rules to a poll, for local and remote polls alike
func newPollView(poll StreamPoll, tally PollTally, isAuthor bool, signedIn bool, ownChoices []int, now time.Time) PollView {

	expired := poll.IsExpired(now)
	voted := isAuthor || (len(ownChoices) > 0)
	showTotals := poll.ShowTotals(now, isAuthor)

	result := PollView{
		Options:     make([]PollViewOption, len(poll.Options)),
		Multiple:    poll.Multiple,
		Expired:     expired,
		EndTime:     poll.EndTime(),
		VotersCount: tally.Voters,
		VotesCount:  tally.Total(),
		ShowTotals:  showTotals,
		OnlyAuthor:  isAuthor && !poll.ShowTotals(now, false),
		IsAuthor:    isAuthor,
		Voted:       voted,
		SignedIn:    signedIn,
		CanVote:     signedIn && !voted && !expired,
	}

	highest := 0

	for index := range poll.Options {
		highest = max(highest, tally.Count(index))
	}

	for index, title := range poll.Options {

		option := PollViewOption{
			Index:  index,
			Title:  title,
			Chosen: slices.Contains(ownChoices, index),
		}

		if showTotals {
			option.Votes = tally.Count(index)
			option.Percent = pollPercent(option.Votes, tally.Voters)
			option.Leading = (option.Votes > 0) && (option.Votes == highest)
		}

		result.Options[index] = option
	}

	return result
}

// IsEmpty returns TRUE if there is no poll to show
func (view PollView) IsEmpty() bool {
	return len(view.Options) == 0
}

// ShowResults returns TRUE if the viewer sees results rather than a ballot: once they voted, once
// the poll ended, or whenever they cannot vote at all
func (view PollView) ShowResults() bool {
	return !view.CanVote
}

// PollHiddenCount is the count a Mastodon API poll option carries while the viewer may not see it.
// toot's PollOption cannot carry Mastodon's null, so the Mastodon API's JSON writers rewrite this
// value to null (handler/mastodon/json.go).  No real count is negative.
const PollHiddenCount = -1

// Toot returns the poll as a Mastodon API Poll.  An option whose count the viewer may not see carries
// PollHiddenCount, which the API writes as null, as Mastodon does.  The poll's own votes_count and
// voters_count are never hidden, also as in Mastodon.
func (view PollView) Toot(id string) object.Poll {

	result := object.Poll{
		ID:          id,
		Expired:     view.Expired,
		Multiple:    view.Multiple,
		VotesCount:  view.VotesCount,
		VotersCount: view.VotersCount,
		Options:     make([]object.PollOption, 0, len(view.Options)),
		Emojis:      []object.CustomEmoji{},
		Voted:       view.Voted,
		OwnVotes:    make([]int, 0),
	}

	if !view.EndTime.IsZero() {
		result.ExpiresAt = MastodonDate(view.EndTime)
	}

	for _, option := range view.Options {

		votes := option.Votes

		if !view.ShowTotals {
			votes = PollHiddenCount
		}

		result.Options = append(result.Options, object.PollOption{
			Title:      option.Title,
			VotesCount: votes,
		})

		if option.Chosen {
			result.OwnVotes = append(result.OwnVotes, option.Index)
		}
	}

	return result
}

// Toot returns a remote poll as a Mastodon API Poll, with the viewer's own choices when they voted
func (poll RemotePoll) Toot(id string, ownChoices []int, now time.Time) object.Poll {

	result := object.Poll{
		ID:          id,
		Expired:     poll.IsExpired(now),
		Multiple:    poll.Multiple,
		VotesCount:  poll.Total(),
		VotersCount: poll.Voters(),
		Options:     make([]object.PollOption, 0, len(poll.Options)),
		Emojis:      []object.CustomEmoji{},
		Voted:       len(ownChoices) > 0,
		OwnVotes:    make([]int, 0, len(ownChoices)),
	}

	if !poll.EndTime.IsZero() {
		result.ExpiresAt = MastodonDate(poll.EndTime)
	}

	for index, title := range poll.Options {
		result.Options = append(result.Options, object.PollOption{
			Title:      title,
			VotesCount: poll.Counts[index],
		})
	}

	result.OwnVotes = append(result.OwnVotes, ownChoices...)
	return result
}

// pollPercent returns `votes` as a whole-number percentage of `voters`.  Measured against voters,
// as Mastodon measures a multiple-choice poll, so each bar says what share of people chose it.
func pollPercent(votes int, voters int) int {

	if voters <= 0 {
		return 0
	}

	return min(100, (votes*100+voters/2)/voters)
}
