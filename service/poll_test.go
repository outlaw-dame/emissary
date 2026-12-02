package service

import (
	"net/http"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// pollTestFixture is a local User's open poll, and a vote on it from a remote actor
func pollTestFixture() (voteTarget, model.User, time.Time) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	user := model.NewUser()
	user.ProfileURL = "https://local.example/@author"

	target := voteTarget{
		PollID:  "6ad8b0000000000000000001",
		OwnerID: user.UserID,
		Poll:    model.StreamPoll{Options: []string{"Tea", "Coffee"}, EndDate: now.Unix() + 3600},
	}

	return target, user, now
}

func voteActivity(actor string, attributedTo string, objectID string, name string) (streams.Document, streams.Document) {

	activity := streams.NewDocument(mapof.Any{
		"type":  "Create",
		"actor": actor,
		"object": mapof.Any{
			"id":           objectID,
			"type":         "Note",
			"name":         name,
			"attributedTo": attributedTo,
			"inReplyTo":    "https://local.example/1",
		},
	})

	return activity, activity.Object()
}

// TestValidateVote covers every reason an inbound vote is refused, and the one it is accepted
func TestValidateVote(t *testing.T) {

	target, user, now := pollTestFixture()
	voter := "https://remote.example/users/alice"

	activity, object := voteActivity(voter, voter, voter+"#votes/1", "Coffee")
	choice, reason := validateVote(target, &user, activity, object, now)
	require.Empty(t, reason)
	require.Equal(t, 1, choice)

	// Attributed to someone other than the signer
	activity, object = voteActivity(voter, "https://remote.example/users/bob", voter+"#votes/1", "Coffee")
	_, reason = validateVote(target, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// An ID on another server than the voter's
	activity, object = voteActivity(voter, voter, "https://other.example/votes/1", "Coffee")
	_, reason = validateVote(target, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// An option the poll does not have
	activity, object = voteActivity(voter, voter, voter+"#votes/1", "Juice")
	_, reason = validateVote(target, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// A closed poll
	activity, object = voteActivity(voter, voter, voter+"#votes/1", "Coffee")
	_, reason = validateVote(target, &user, activity, object, now.Add(2*time.Hour))
	require.NotEmpty(t, reason)

	// The author voting on their own poll
	author := user.ActivityPubURL()
	activity, object = voteActivity(author, author, author+"/votes/1", "Coffee")
	_, reason = validateVote(target, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// A poll that belongs to someone else's inbox
	stranger := model.NewUser()
	activity, object = voteActivity(voter, voter, voter+"#votes/1", "Coffee")
	_, reason = validateVote(target, &stranger, activity, object, now)
	require.NotEmpty(t, reason)
}

// TestNewPollVoteActivity is the vote exactly as Mastodon sends one
func TestNewPollVoteActivity(t *testing.T) {

	ballotID := primitive.NewObjectID()
	activity := NewPollVoteActivity("https://local.example/@me", "https://remote.example/users/author", "https://remote.example/statuses/1", "Coffee", ballotID, 1)

	require.Equal(t, vocab.ActivityTypeCreate, activity.Type())
	require.Equal(t, "https://local.example/@me", activity.ActorID())
	require.False(t, activity.IsPublic())

	note := activity.Object()
	require.Equal(t, vocab.ObjectTypeNote, note.Type())
	require.Equal(t, "Coffee", note.Name())
	require.Equal(t, "https://remote.example/statuses/1", note.InReplyTo().ID())
	require.Equal(t, "https://local.example/@me", note.AttributedTo().ID())
	require.Empty(t, note.Content())
	require.Equal(t, "https://local.example/@me/pub/votes/"+ballotID.Hex()+"/1", note.ID())
	require.True(t, model.IsPollVote(note))
}

func TestSameOrigin(t *testing.T) {
	require.True(t, sameOrigin("https://a.example/1", "https://a.example/users/x"))
	require.False(t, sameOrigin("https://a.example/1", "https://b.example/users/x"))
	require.False(t, sameOrigin("http://a.example/1", "https://a.example/users/x"))
	require.False(t, sameOrigin("urn:uuid:1", "https://a.example/users/x"))
}

// TestValidateVote_DirectMessagePoll: a poll in a direct message takes votes from its participants only
func TestValidateVote_DirectMessagePoll(t *testing.T) {

	target, user, now := pollTestFixture()
	alice := "https://remote.example/users/alice"
	mallory := "https://elsewhere.example/users/mallory"
	target.Participants = []string{alice, "https://other.example/users/bob"}

	activity, object := voteActivity(alice, alice, alice+"#votes/1", "Tea")
	choice, reason := validateVote(target, &user, activity, object, now)
	require.Empty(t, reason)
	require.Equal(t, 0, choice)

	activity, object = voteActivity(mallory, mallory, mallory+"#votes/1", "Tea")
	_, reason = validateVote(target, &user, activity, object, now)
	require.Equal(t, "voter is not in the conversation", reason)

	// An empty conversation takes no votes at all
	target.Participants = []string{}
	activity, object = voteActivity(alice, alice, alice+"#votes/1", "Tea")
	_, reason = validateVote(target, &user, activity, object, now)
	require.NotEmpty(t, reason)
}

// TestDirectQuestion keeps a direct message's addressing on its poll and on every Update of it
func TestDirectQuestion(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	participants := []any{"https://remote.example/users/alice", "https://local.example/@bob"}

	note := mapof.Any{
		"id":           "https://local.example/@author/pub/objects/1",
		"type":         "Note",
		"attributedTo": "https://local.example/@author",
		"content":      "<p>Lunch?</p>",
		"to":           participants,
	}

	poll := model.StreamPoll{Options: []string{"Tacos", "Pho"}, HideTotals: true, EndDate: now.Unix() + 3600}
	question := DirectQuestion(note, poll, now)

	require.Equal(t, "Question", question["type"])
	require.Equal(t, true, question[model.PropertyPollHideTotals])
	require.Equal(t, participants, question["to"])
	require.False(t, streams.NewDocument(question).IsPublic())

	// It reads back as the same poll
	remote, ok := model.ParseRemotePoll(streams.NewDocument(question))
	require.True(t, ok)
	require.Equal(t, poll.EndDate, remote.StreamPoll(true, now).EndDate)

	// Counts are written in, still hidden while open
	updated := DirectQuestionWithTally(question, poll, model.PollTally{Counts: []int{2, 1}, Voters: 3}, now)
	require.Equal(t, 3, updated[model.PropertyVotersCount])
	require.Equal(t, 0, updated["oneOf"].([]mapof.Any)[0]["replies"].(mapof.Any)["totalItems"])

	// The Update goes to the participants, from the author, and never to Public
	update := DirectQuestionUpdate(updated)
	require.Equal(t, "Update", update.Type())
	require.Equal(t, "https://local.example/@author", update.ActorID())
	require.False(t, update.IsPublic())
	require.ElementsMatch(t, []string{"https://remote.example/users/alice", "https://local.example/@bob"}, update.Recipients())
	require.NotContains(t, update.Map(), "cc")

	// Once closed, the counts show and `closed` is written
	closed := DirectQuestionWithTally(updated, poll, model.PollTally{Counts: []int{2, 1}, Voters: 3}, now.Add(2*time.Hour))
	require.Equal(t, 2, closed["oneOf"].([]mapof.Any)[0]["replies"].(mapof.Any)["totalItems"])
	require.Contains(t, closed, "closed")
}

// TestNotify_PollUpdateIsQuiet: an Update of a poll in a direct message names its participants, and
// would otherwise notify each of them as a direct message on every vote
func TestNotify_PollUpdateIsQuiet(t *testing.T) {

	user := model.NewUser()
	user.ProfileURL = "https://local.example/@bob"

	activity := streams.NewDocument(mapof.Any{
		"type":  "Update",
		"actor": "https://remote.example/users/alice",
		"to":    []any{user.ProfileURL},
		"object": mapof.Any{
			"type":  "Question",
			"to":    []any{user.ProfileURL},
			"oneOf": []any{mapof.Any{"type": "Note", "name": "Tea"}, mapof.Any{"type": "Note", "name": "Coffee"}},
		},
	})

	// A zero service would panic on any database call, so returning nil proves nothing was written
	notificationService := NewNotification()
	require.NoError(t, notificationService.notifyFromCreateOrUpdate(nil, &user, activity))
}

// TestSendStreamUpdate_IsTransient: a poll's Update is one ActivityPub send with no outbox record and
// no email.  The Poll service holds no Outbox (the service that records, emails, and announces), so
// the only way out is sendTransient, which this test counts.
func TestSendStreamUpdate_IsTransient(t *testing.T) {

	author := model.NewUser()
	author.ProfileURL = "https://local.example/@author"

	stream := model.NewStream()
	stream.URL = "https://local.example/" + stream.StreamID.Hex()
	stream.Poll = model.StreamPoll{Options: []string{"Tea", "Coffee"}, EndDate: time.Now().Unix() + 3600}

	sent := make([]mapof.Any, 0)
	cached := 0

	service := Poll{
		streamJSONLD: func(data.Session, *model.Stream) mapof.Any {
			return mapof.Any{"id": stream.URL, "type": "Question", "to": []any{vocab.NamespaceActivityStreamsPublic}}
		},
		cacheDocument: func(streams.Document) error { cached++; return nil },
		sendTransient: func(_ data.Session, activity mapof.Any) error { sent = append(sent, activity); return nil },
		remoteVoters: func(data.Session, string) ([]string, error) {
			return []string{"https://remote.example/users/alice"}, nil
		},
	}

	require.NoError(t, service.sendStreamUpdate(nil, &author, &stream))
	require.Len(t, sent, 1)
	require.Equal(t, 1, cached)

	activity := streams.NewDocument(sent[0])
	require.Equal(t, "Update", activity.Type())
	require.Equal(t, author.ProfileURL, activity.ActorID())
	require.Contains(t, activity.ID(), "#poll-updates/")
	require.ElementsMatch(t, []string{vocab.NamespaceActivityStreamsPublic, author.ProfileURL + "/pub/followers", "https://remote.example/users/alice"}, activity.Recipients())
}

// TestPollUpdateActivity_KeepsTheAudience: a Circle-only poll's Update never gains Public or the
// followers collection; it reaches the people it named and the people who voted
func TestPollUpdateActivity_KeepsTheAudience(t *testing.T) {

	object := mapof.Any{"id": "https://local.example/1", "type": "Question", "cc": []any{"https://remote.example/users/mentioned"}}
	voters := []string{"https://remote.example/users/alice", "https://remote.example/users/mentioned", "https://local.example/@author"}

	activity := streams.NewDocument(PollUpdateActivity(object, "https://local.example/@author", "https://local.example/@author/pub/followers", voters, "https://local.example/1#poll-updates/1"))

	require.False(t, activity.IsPublic())
	require.ElementsMatch(t, []string{"https://remote.example/users/mentioned", "https://remote.example/users/alice"}, activity.Recipients())
}

// TestValidateVote_Unpublished: a draft takes no votes
func TestValidateVote_Unpublished(t *testing.T) {

	target, user, now := pollTestFixture()
	target.Unpublished = true
	voter := "https://remote.example/users/alice"

	activity, object := voteActivity(voter, voter, voter+"#votes/1", "Tea")
	_, reason := validateVote(target, &user, activity, object, now)
	require.Equal(t, "poll is not published", reason)
}

// TestVote_RaceIsAlreadyVoted: when another server stores this voter's ballot between the check and
// the insert, the vote answers 422 "already voted", never a 500
func TestVote_RaceIsAlreadyVoted(t *testing.T) {

	user := model.NewUser()
	user.ProfileURL = "https://local.example/@voter"

	stream := model.NewStream()
	stream.PublishDate = time.Now().Unix() - 60
	stream.Poll = model.StreamPoll{Options: []string{"Tea", "Coffee"}, EndDate: time.Now().Unix() + 3600}

	service := Poll{
		loadBallot:   func(data.Session, string, string, *model.PollVote) error { return derp.NotFound("test", "none yet") },
		insertBallot: func(data.Session, *model.PollVote) (bool, error) { return false, nil }, // the unique index refused it
	}

	err := service.Vote(nil, &user, &stream, []int{1})
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
}
