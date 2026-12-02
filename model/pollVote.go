package model

import (
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// PollVote is one voter's ballot on one poll: every choice they made, in one document.
//
// One document per (poll, voter) is what keeps voting safe with several servers sharing a
// database: the unique index on (pollId, voterUrl) refuses a second ballot outright, so a
// single-choice poll can never count anyone twice, whichever server each request reaches.
//
// A ballot records two kinds of vote:
//   - a vote ON A LOCAL POLL, by a local User or a remote actor.  PollID is the Stream's hex ID.
//   - a vote BY A LOCAL USER on a remote poll.  PollID is the Question's ActivityPub ID, and the
//     ballot exists so the Mastodon API can answer `voted` and `own_votes`, and so the voter
//     hears when the poll closes.  The remote author keeps the tally.
type PollVote struct {
	PollVoteID primitive.ObjectID `json:"pollVoteId" bson:"_id"`                // Unique ID of this ballot
	PollID     string             `json:"pollId"     bson:"pollId"`             // Local Stream hex ID, or a remote Question's ActivityPub ID
	StreamID   primitive.ObjectID `json:"streamId"   bson:"streamId,omitempty"` // The local Stream that holds the poll.  Zero for a remote poll.
	VoterURL   string             `json:"voterUrl"   bson:"voterUrl"`           // ActivityPub ID of the voter
	UserID     primitive.ObjectID `json:"userId"     bson:"userId,omitempty"`   // The local User who voted.  Zero for a remote voter.
	Choices    []int              `json:"choices"    bson:"choices"`            // Indexes of the chosen options
	CreateDate int64              `json:"createDate" bson:"createDate"`         // Unix epoch SECONDS when the ballot was first cast
}

// NewPollVote returns a fully initialized PollVote
func NewPollVote() PollVote {
	return PollVote{
		PollVoteID: primitive.NewObjectID(),
		Choices:    make([]int, 0),
	}
}

// PollVoteFields returns the fields loaded for a PollVote
func PollVoteFields() []string {
	return []string{"_id", "pollId", "streamId", "voterUrl", "userId", "choices", "createDate"}
}

// Fields returns the fields loaded for a PollVote
func (vote PollVote) Fields() []string {
	return PollVoteFields()
}

// PollTally is a poll's counts, read from its ballots
type PollTally struct {
	Counts []int // Votes for each option, by index
	Voters int   // How many ballots: the number of people who voted
}

// NewPollTally returns an empty tally for a poll with this many options
func NewPollTally(options int) PollTally {
	return PollTally{
		Counts: make([]int, options),
	}
}

// Total returns the number of votes cast across every option.  On a multiple-choice poll this can
// be more than the number of voters.
func (tally PollTally) Total() int {

	result := 0

	for _, count := range tally.Counts {
		result += count
	}

	return result
}

// Count returns the votes for one option, and zero for an index the tally does not hold
func (tally PollTally) Count(index int) int {

	if (index < 0) || (index >= len(tally.Counts)) {
		return 0
	}

	return tally.Counts[index]
}
