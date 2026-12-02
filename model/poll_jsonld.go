package model

import (
	"strings"
	"time"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/convert"
	"github.com/benpate/rosetta/mapof"
)

// PropertyVotersCount is Mastodon's count of the people who voted on a Question
const PropertyVotersCount = "votersCount"

// ContextPollTerms declares votersCount exactly as Mastodon does.  hannibal's toot context binds the
// `toot` prefix to https://joinmastodon.org/ns#, which is not the IRI Mastodon writes, so the term
// carries its own full IRI (see ContextMastodonTerms for the same problem on the actor).
var ContextPollTerms = map[string]any{
	PropertyVotersCount: map[string]any{"@id": mastodonNamespace + "votersCount"},
}

// PollJSONLD returns the properties that turn a Stream's object into an ActivityPub Question, as
// Mastodon publishes one: `oneOf` (single choice) or `anyOf` (multiple choice), each option a Note
// with a `name` and a `replies` collection whose totalItems is that option's count, `endTime`,
// `votersCount`, and `closed` once voting has ended.
//
// RULE: Hidden totals stay hidden on the wire.  Until the poll closes, a poll with HideTotals
// publishes every option's count as zero, as Mastodon does (it publishes them as null), so a remote
// server cannot show what the author chose to hide.  votersCount is not hidden, matching Mastodon.
func PollJSONLD(poll StreamPoll, tally PollTally, now time.Time) mapof.Any {

	showCounts := poll.ShowTotals(now, false)
	options := make([]mapof.Any, 0, len(poll.Options))

	for index, name := range poll.Options {

		count := 0

		if showCounts {
			count = tally.Count(index)
		}

		options = append(options, mapof.Any{
			vocab.PropertyType: vocab.ObjectTypeNote,
			vocab.PropertyName: name,
			vocab.PropertyReplies: mapof.Any{
				vocab.PropertyType:       vocab.CoreTypeCollection,
				vocab.PropertyTotalItems: count,
			},
		})
	}

	result := mapof.Any{
		vocab.PropertyType:  vocab.ActivityTypeQuestion,
		PropertyVotersCount: tally.Voters,
	}

	if poll.Multiple {
		result[vocab.PropertyAnyOf] = options
	} else {
		result[vocab.PropertyOneOf] = options
	}

	if endTime := poll.EndTime(); !endTime.IsZero() {
		result[vocab.PropertyEndTime] = endTime.Format(time.RFC3339)
	}

	// Mastodon writes `closed` as the moment voting ended
	if poll.IsExpired(now) {

		closed := poll.EndTime()

		if closed.IsZero() || ((poll.ClosedDate > 0) && (poll.ClosedDate < poll.EndDate)) {
			closed = time.Unix(poll.ClosedDate, 0).UTC()
		}

		result[vocab.PropertyClosed] = closed.Format(time.RFC3339)
	}

	return result
}

// RemotePoll is a poll read from another server's Question
type RemotePoll struct {
	URL         string    // The Question's ActivityPub ID
	Options     []string  // Option names, in order
	Counts      []int     // Votes for each option, as the author's server reports them
	Multiple    bool      // TRUE for anyOf
	EndTime     time.Time // When voting ends (zero when the Question names no end)
	Closed      bool      // TRUE if the Question says it is closed
	VotersCount int       // How many people voted, or -1 when the Question does not say
}

// ParseRemotePoll reads a Question document.  It returns FALSE for anything that is not a usable
// poll: not a Question, or a Question with no options.
//
// It tolerates what other servers publish: `closed` as a date (Mastodon), as a boolean (some
// Misskey forks and Pleroma), or missing; `endTime` missing; options with no `replies`; and a
// missing `votersCount` (Pleroma, older Misskey).  A Question with both oneOf and anyOf is read as
// single-choice, as Mastodon reads it.
func ParseRemotePoll(document streams.Document) (RemotePoll, bool) {

	if document.Type() != vocab.ActivityTypeQuestion {
		return RemotePoll{}, false
	}

	result := RemotePoll{
		URL:         document.ID(),
		VotersCount: -1,
	}

	options := document.OneOf()

	if options.Len() == 0 {
		options = document.AnyOf()
		result.Multiple = true
	}

	for option := range options.Range() {

		name := strings.TrimSpace(option.Name())

		if name == "" {
			continue
		}

		result.Options = append(result.Options, name)
		result.Counts = append(result.Counts, max(0, option.Replies().TotalItems()))
	}

	if len(result.Options) == 0 {
		return RemotePoll{}, false
	}

	result.EndTime = document.EndTime()

	// `closed` is a date, a boolean, or absent
	closed := document.Closed()

	switch value := closed.Value().(type) {
	case bool:
		result.Closed = value
	case string:
		if parsed, ok := convert.TimeOk(value, time.Time{}); ok {
			result.Closed = true
			if result.EndTime.IsZero() || parsed.Before(result.EndTime) {
				result.EndTime = parsed
			}
		} else {
			result.Closed = convert.Bool(value)
		}
	}

	if votersCount := document.Get(PropertyVotersCount); votersCount.NotNil() {
		result.VotersCount = max(0, votersCount.Int())
	}

	return result, true
}

// IsExpired returns TRUE once voting has ended on the remote poll
func (poll RemotePoll) IsExpired(now time.Time) bool {

	if poll.Closed {
		return true
	}

	return !poll.EndTime.IsZero() && !now.Before(poll.EndTime)
}

// Total returns the number of votes the remote server reports
func (poll RemotePoll) Total() int {

	result := 0

	for _, count := range poll.Counts {
		result += count
	}

	return result
}

// Voters returns the number of people who voted.  When the Question does not say, a single-choice
// poll's voters are its votes, and a multiple-choice poll's are unknown (zero).
func (poll RemotePoll) Voters() int {

	if poll.VotersCount >= 0 {
		return poll.VotersCount
	}

	if !poll.Multiple {
		return poll.Total()
	}

	return 0
}

// IsPollVote returns TRUE if a document is a vote on a poll, as Mastodon sends one: a Note with a
// `name` (the chosen option), an `inReplyTo` (the Question), and no content.
func IsPollVote(document streams.Document) bool {

	if document.Type() != vocab.ObjectTypeNote {
		return false
	}

	if strings.TrimSpace(document.Name()) == "" {
		return false
	}

	if document.InReplyTo().ID() == "" {
		return false
	}

	return strings.TrimSpace(document.Content()) == ""
}

// PropertyPollHideTotals marks a poll that hides its counts until it closes.  ActivityPub has no term
// for it, so it is kept only on Questions this server stores itself (a poll in a direct message is
// one of its author's Objects), under the emissary: prefix that other servers ignore.
const PropertyPollHideTotals = "emissary:hideTotals"

// StreamPoll returns the poll a Question describes, in the shape local polls use, so the same rules
// (open, valid choices, hidden totals) apply to a Question stored as an Object.  A closed Question's
// ClosedDate is its end, or now when it has none.
func (poll RemotePoll) StreamPoll(hideTotals bool, now time.Time) StreamPoll {

	result := StreamPoll{
		Options:    poll.Options,
		Multiple:   poll.Multiple,
		HideTotals: hideTotals,
	}

	if !poll.EndTime.IsZero() {
		result.EndDate = poll.EndTime.Unix()
	}

	if poll.Closed {
		result.ClosedDate = result.EndDate

		if result.ClosedDate <= 0 {
			result.ClosedDate = now.Unix()
		}
	}

	return result
}

// QuestionRecipientsInclude returns TRUE if an actor may see a Question: anyone for a public one, and
// only its author and the actors it is addressed to otherwise (a poll in a direct message).
func QuestionRecipientsInclude(question streams.Document, actorURL string) bool {

	if question.IsPublic() {
		return true
	}

	if actorURL == "" {
		return false
	}

	if question.AttributedTo().ID() == actorURL {
		return true
	}

	for _, recipient := range question.Recipients() {
		if recipient == actorURL {
			return true
		}
	}

	return false
}

// QuestionAddressedTo returns TRUE if a Question names this address (a collection, such as its
// author's followers) among its recipients
func QuestionAddressedTo(question streams.Document, address string) bool {

	if address == "" {
		return false
	}

	for _, recipient := range question.Recipients() {
		if recipient == address {
			return true
		}
	}

	return false
}
