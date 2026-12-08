package model

import (
	"strings"
	"testing"
	"time"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

var pollTestNow = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func TestNewStreamPoll_AcceptsMastodonLimits(t *testing.T) {

	poll, err := NewStreamPoll([]string{" Tea ", "Coffee", "Water", strings.Repeat("é", 50)}, PollMaxExpiration, true, true, pollTestNow)
	require.NoError(t, err)
	require.Equal(t, []string{"Tea", "Coffee", "Water", strings.Repeat("é", 50)}, []string(poll.Options))
	require.True(t, poll.Multiple)
	require.True(t, poll.HideTotals)
	require.Equal(t, pollTestNow.Unix()+PollMaxExpiration, poll.EndDate)

	_, err = NewStreamPoll([]string{"a", "b"}, PollMinExpiration, false, false, pollTestNow)
	require.NoError(t, err)
}

func TestNewStreamPoll_RefusesWhatMastodonRefuses(t *testing.T) {

	cases := map[string]struct {
		options   []string
		expiresIn int
	}{
		"one choice":        {[]string{"a"}, 3600},
		"five choices":      {[]string{"a", "b", "c", "d", "e"}, 3600},
		"blank choice":      {[]string{"a", "  "}, 3600},
		"repeated choice":   {[]string{"Yes", "YES"}, 3600},
		"51 characters":     {[]string{"a", strings.Repeat("x", 51)}, 3600},
		"under 5 minutes":   {[]string{"a", "b"}, PollMinExpiration - 1},
		"over one month":    {[]string{"a", "b"}, PollMaxExpiration + 1},
		"no choices at all": {nil, 3600},
	}

	for name, test := range cases {
		_, err := NewStreamPoll(test.options, test.expiresIn, false, false, pollTestNow)
		require.Error(t, err, name)
	}
}

func TestStreamPoll_ValidateChoices(t *testing.T) {

	single := StreamPoll{Options: []string{"a", "b", "c"}}
	multiple := StreamPoll{Options: []string{"a", "b", "c"}, Multiple: true}

	require.NoError(t, single.ValidateChoices([]int{2}))
	require.Error(t, single.ValidateChoices([]int{0, 1}))
	require.Error(t, single.ValidateChoices(nil))
	require.Error(t, single.ValidateChoices([]int{3}))
	require.Error(t, single.ValidateChoices([]int{-1}))

	require.NoError(t, multiple.ValidateChoices([]int{0, 2}))
	require.Error(t, multiple.ValidateChoices([]int{1, 1}))
}

func TestStreamPoll_ExpiryAndTotals(t *testing.T) {

	poll := StreamPoll{Options: []string{"a", "b"}, HideTotals: true, EndDate: pollTestNow.Unix() + 60}

	require.False(t, poll.IsExpired(pollTestNow))
	require.True(t, poll.IsExpired(pollTestNow.Add(time.Minute)))

	// Hidden from everyone but the author until it closes
	require.False(t, poll.ShowTotals(pollTestNow, false))
	require.True(t, poll.ShowTotals(pollTestNow, true))
	require.True(t, poll.ShowTotals(pollTestNow.Add(time.Hour), false))

	// A poll the close task already closed stays closed, whatever its end date says
	poll.ClosedDate = pollTestNow.Unix() - 1
	poll.EndDate = pollTestNow.Unix() + 3600
	require.True(t, poll.IsExpired(pollTestNow))
}

func TestStreamPoll_SameChoices(t *testing.T) {

	poll := StreamPoll{Options: []string{"a", "b"}}
	require.True(t, poll.SameChoices(StreamPoll{Options: []string{"a", "b"}, HideTotals: true}))
	require.False(t, poll.SameChoices(StreamPoll{Options: []string{"b", "a"}}))
	require.False(t, poll.SameChoices(StreamPoll{Options: []string{"a", "b"}, Multiple: true}))
	require.False(t, poll.SameChoices(StreamPoll{Options: []string{"a", "b", "c"}}))
}

// TestPollJSONLD_SingleChoice is the Question Mastodon publishes for a single-choice poll
func TestPollJSONLD_SingleChoice(t *testing.T) {

	poll := StreamPoll{Options: []string{"Tea", "Coffee"}, EndDate: pollTestNow.Unix() + 3600}
	tally := PollTally{Counts: []int{3, 1}, Voters: 4}

	result := PollJSONLD(poll, tally, pollTestNow)

	require.Equal(t, "Question", result[vocab.PropertyType])
	require.Equal(t, 4, result[PropertyVotersCount])
	require.Equal(t, "2026-12-01T13:00:00Z", result[vocab.PropertyEndTime])
	require.NotContains(t, result, vocab.PropertyClosed)
	require.NotContains(t, result, vocab.PropertyAnyOf)

	options := result[vocab.PropertyOneOf].([]mapof.Any)
	require.Len(t, options, 2)
	require.Equal(t, "Note", options[0][vocab.PropertyType])
	require.Equal(t, "Tea", options[0][vocab.PropertyName])
	require.Equal(t, mapof.Any{vocab.PropertyType: "Collection", vocab.PropertyTotalItems: 3}, options[0][vocab.PropertyReplies])
}

// TestPollJSONLD_MultipleHiddenThenClosed: anyOf, counts zeroed while hidden, real once closed
func TestPollJSONLD_MultipleHiddenThenClosed(t *testing.T) {

	poll := StreamPoll{Options: []string{"Tea", "Coffee"}, Multiple: true, HideTotals: true, EndDate: pollTestNow.Unix() + 3600}
	tally := PollTally{Counts: []int{3, 2}, Voters: 4}

	open := PollJSONLD(poll, tally, pollTestNow)
	options := open[vocab.PropertyAnyOf].([]mapof.Any)
	require.Equal(t, 0, options[0][vocab.PropertyReplies].(mapof.Any)[vocab.PropertyTotalItems])
	require.Equal(t, 4, open[PropertyVotersCount])

	closed := PollJSONLD(poll, tally, pollTestNow.Add(2*time.Hour))
	options = closed[vocab.PropertyAnyOf].([]mapof.Any)
	require.Equal(t, 3, options[0][vocab.PropertyReplies].(mapof.Any)[vocab.PropertyTotalItems])
	require.Equal(t, "2026-12-01T13:00:00Z", closed[vocab.PropertyClosed])
}

// TestParseRemotePoll_RoundTrip: what we publish, we read back
func TestParseRemotePoll_RoundTrip(t *testing.T) {

	poll := StreamPoll{Options: []string{"Tea", "Coffee"}, EndDate: pollTestNow.Unix() + 3600}
	document := PollJSONLD(poll, PollTally{Counts: []int{3, 1}, Voters: 4}, pollTestNow)
	document[vocab.PropertyID] = "https://example.com/1"

	remote, ok := ParseRemotePoll(streams.NewDocument(document))
	require.True(t, ok)
	require.Equal(t, []string{"Tea", "Coffee"}, remote.Options)
	require.Equal(t, []int{3, 1}, remote.Counts)
	require.False(t, remote.Multiple)
	require.Equal(t, 4, remote.Voters())
	require.False(t, remote.IsExpired(pollTestNow))
	require.True(t, remote.IsExpired(pollTestNow.Add(2*time.Hour)))
}

// TestParseRemotePoll_ToleratesOtherServers reads the shapes Pleroma, Misskey, and GoToSocial send
func TestParseRemotePoll_ToleratesOtherServers(t *testing.T) {

	option := func(name string, count any) mapof.Any {
		return mapof.Any{"type": "Note", "name": name, "replies": mapof.Any{"type": "Collection", "totalItems": count}}
	}

	// closed as a boolean, no votersCount, no endTime
	misskey := streams.NewDocument(mapof.Any{
		"id":     "https://misskey.example/notes/1",
		"type":   "Question",
		"anyOf":  []any{option("A", 2), option("B", 5)},
		"closed": true,
	})

	remote, ok := ParseRemotePoll(misskey)
	require.True(t, ok)
	require.True(t, remote.Multiple)
	require.True(t, remote.IsExpired(pollTestNow))
	require.Equal(t, 0, remote.Voters()) // Unknown on a multiple-choice poll
	require.Equal(t, 7, remote.Total())

	// closed as a date, single choice, no votersCount: voters are the votes
	pleroma := streams.NewDocument(mapof.Any{
		"id":      "https://pleroma.example/objects/1",
		"type":    "Question",
		"oneOf":   []any{option("A", 2), option("B", 1)},
		"endTime": "2026-12-02T00:00:00Z",
		"closed":  "2026-11-30T00:00:00Z",
	})

	remote, ok = ParseRemotePoll(pleroma)
	require.True(t, ok)
	require.False(t, remote.Multiple)
	require.True(t, remote.IsExpired(pollTestNow))
	require.Equal(t, 3, remote.Voters())
	require.Equal(t, "2026-11-30T00:00:00Z", remote.EndTime.UTC().Format(time.RFC3339))

	// options with no replies at all
	bare := streams.NewDocument(mapof.Any{"id": "x", "type": "Question", "oneOf": []any{mapof.Any{"type": "Note", "name": "A"}, mapof.Any{"type": "Note", "name": "B"}}})
	remote, ok = ParseRemotePoll(bare)
	require.True(t, ok)
	require.Equal(t, []int{0, 0}, remote.Counts)

	// Not a poll
	_, ok = ParseRemotePoll(streams.NewDocument(mapof.Any{"type": "Note", "content": "hi"}))
	require.False(t, ok)
	_, ok = ParseRemotePoll(streams.NewDocument(mapof.Any{"type": "Question"}))
	require.False(t, ok)
}

func TestIsPollVote(t *testing.T) {

	vote := streams.NewDocument(mapof.Any{"type": "Note", "name": "Tea", "inReplyTo": "https://example.com/1"})
	require.True(t, IsPollVote(vote))

	reply := streams.NewDocument(mapof.Any{"type": "Note", "name": "Tea", "inReplyTo": "https://example.com/1", "content": "<p>I like tea</p>"})
	require.False(t, IsPollVote(reply))

	unnamed := streams.NewDocument(mapof.Any{"type": "Note", "inReplyTo": "https://example.com/1"})
	require.False(t, IsPollVote(unnamed))

	orphan := streams.NewDocument(mapof.Any{"type": "Note", "name": "Tea"})
	require.False(t, IsPollVote(orphan))
}

// TestPollView_HiddenTotals: the author sees counts that a voter does not, until the poll closes
func TestPollView_HiddenTotals(t *testing.T) {

	authorID := primitive.NewObjectID()
	voterID := primitive.NewObjectID()

	stream := NewStream()
	stream.AttributedTo.UserID = authorID
	stream.Poll = StreamPoll{Options: []string{"Tea", "Coffee"}, HideTotals: true, EndDate: pollTestNow.Unix() + 3600}
	tally := PollTally{Counts: []int{3, 1}, Voters: 4}

	author := NewPollView(&stream, tally, authorID, nil, pollTestNow)
	require.True(t, author.ShowTotals)
	require.True(t, author.OnlyAuthor)
	require.True(t, author.Voted)
	require.False(t, author.CanVote)
	require.Equal(t, 75, author.Options[0].Percent)
	require.True(t, author.Options[0].Leading)

	voter := NewPollView(&stream, tally, voterID, []int{1}, pollTestNow)
	require.False(t, voter.ShowTotals)
	require.True(t, voter.Voted)
	require.Zero(t, voter.Options[0].Votes)
	require.True(t, voter.Options[1].Chosen)

	toot := voter.Toot(stream.StreamID.Hex())
	require.Equal(t, []int{1}, toot.OwnVotes)
	require.True(t, toot.Voted)
	require.Equal(t, 4, toot.VotesCount)
	require.Equal(t, PollHiddenCount, toot.Options[0].VotesCount)
	require.Equal(t, "2026-12-01T13:00:00.000Z", toot.ExpiresAt)

	anonymous := NewPollView(&stream, tally, primitive.NilObjectID, nil, pollTestNow)
	require.False(t, anonymous.CanVote)
	require.False(t, anonymous.SignedIn)

	newcomer := NewPollView(&stream, tally, primitive.NewObjectID(), nil, pollTestNow)
	require.True(t, newcomer.CanVote)

	closed := NewPollView(&stream, tally, voterID, []int{1}, pollTestNow.Add(2*time.Hour))
	require.True(t, closed.Expired)
	require.True(t, closed.ShowTotals)
	require.Equal(t, 3, closed.Options[0].Votes)
}

// TestQuestionRecipientsInclude: a public poll is everyone's; a direct message's is its author's and
// its participants' only
func TestQuestionRecipientsInclude(t *testing.T) {

	public := streams.NewDocument(mapof.Any{"type": "Question", "to": []any{vocab.NamespaceASPublic}})
	require.True(t, QuestionRecipientsInclude(public, ""))

	direct := streams.NewDocument(mapof.Any{
		"type":         "Question",
		"attributedTo": "https://a.example/users/author",
		"to":           []any{"https://b.example/users/alice"},
		"cc":           []any{"https://c.example/users/bob"},
	})

	require.True(t, QuestionRecipientsInclude(direct, "https://a.example/users/author"))
	require.True(t, QuestionRecipientsInclude(direct, "https://b.example/users/alice"))
	require.True(t, QuestionRecipientsInclude(direct, "https://c.example/users/bob"))
	require.False(t, QuestionRecipientsInclude(direct, "https://d.example/users/mallory"))
	require.False(t, QuestionRecipientsInclude(direct, ""))
}

// TestQuestionAddressedTo finds a followers-only poll's followers collection among its recipients
func TestQuestionAddressedTo(t *testing.T) {

	question := streams.NewDocument(mapof.Any{
		"type":         "Question",
		"attributedTo": "https://a.example/users/author",
		"to":           []any{"https://a.example/users/author/followers"},
	})

	require.False(t, QuestionRecipientsInclude(question, "https://b.example/users/follower"))
	require.True(t, QuestionAddressedTo(question, "https://a.example/users/author/followers"))
	require.False(t, QuestionAddressedTo(question, "https://a.example/users/other/followers"))
	require.False(t, QuestionAddressedTo(question, ""))
}

// TestNewRemotePollView: a poll stored as a direct message's Question is drawn by the same rules as a Stream's
func TestNewRemotePollView(t *testing.T) {

	poll := RemotePoll{
		URL:         "https://example.com/@a/pub/objects/1",
		Options:     []string{"Tea", "Coffee"},
		Counts:      []int{3, 1},
		VotersCount: 4,
		EndTime:     pollTestNow.Add(time.Hour),
	}

	// Someone it was sent to, who has not voted: a ballot, with the counts the author's server reports
	voter := NewRemotePollView(poll, false, false, true, nil, pollTestNow)
	require.True(t, voter.CanVote)
	require.False(t, voter.ShowResults())
	require.True(t, voter.ShowTotals)
	require.Equal(t, 4, voter.VotersCount)
	require.Equal(t, 75, voter.Options[0].Percent)

	// Once they voted: results, with their own choice
	voted := NewRemotePollView(poll, false, false, true, []int{1}, pollTestNow)
	require.False(t, voted.CanVote)
	require.True(t, voted.ShowResults())
	require.True(t, voted.Options[1].Chosen)
	require.Equal(t, []int{1}, voted.Toot("p").OwnVotes)

	// The author has voted by writing it, and sees counts they hid from everyone else
	hidden := NewRemotePollView(poll, true, true, true, nil, pollTestNow)
	require.True(t, hidden.IsAuthor)
	require.True(t, hidden.Voted)
	require.False(t, hidden.CanVote)
	require.True(t, hidden.OnlyAuthor)
	require.Equal(t, 3, hidden.Options[0].Votes)

	// A hidden poll shows its counts to no one else until it ends
	other := NewRemotePollView(poll, true, false, true, []int{0}, pollTestNow)
	require.False(t, other.ShowTotals)
	require.Zero(t, other.Options[0].Votes)

	closed := NewRemotePollView(poll, true, false, true, []int{0}, pollTestNow.Add(2*time.Hour))
	require.True(t, closed.Expired)
	require.True(t, closed.ShowTotals)
	require.Equal(t, 3, closed.Options[0].Votes)

	// A visitor who is not signed in cannot vote
	require.False(t, NewRemotePollView(poll, false, false, false, nil, pollTestNow).CanVote)
}
