package service

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// pollTestFixture is a local User's open poll, and a vote on it from a remote actor
func pollTestFixture() (model.Stream, model.User, time.Time) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	user := model.NewUser()
	user.ProfileURL = "https://local.example/@author"

	stream := model.NewStream()
	stream.AttributedTo.UserID = user.UserID
	stream.Poll = model.StreamPoll{Options: []string{"Tea", "Coffee"}, EndDate: now.Unix() + 3600}

	return stream, user, now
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

// TestValidateRemoteVote covers every reason an inbound vote is refused, and the one it is accepted
func TestValidateRemoteVote(t *testing.T) {

	stream, user, now := pollTestFixture()
	voter := "https://remote.example/users/alice"

	activity, object := voteActivity(voter, voter, voter+"#votes/1", "Coffee")
	choice, reason := validateRemoteVote(&stream, &user, activity, object, now)
	require.Empty(t, reason)
	require.Equal(t, 1, choice)

	// Attributed to someone other than the signer
	activity, object = voteActivity(voter, "https://remote.example/users/bob", voter+"#votes/1", "Coffee")
	_, reason = validateRemoteVote(&stream, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// An ID on another server than the voter's
	activity, object = voteActivity(voter, voter, "https://other.example/votes/1", "Coffee")
	_, reason = validateRemoteVote(&stream, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// An option the poll does not have
	activity, object = voteActivity(voter, voter, voter+"#votes/1", "Juice")
	_, reason = validateRemoteVote(&stream, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// A closed poll
	activity, object = voteActivity(voter, voter, voter+"#votes/1", "Coffee")
	_, reason = validateRemoteVote(&stream, &user, activity, object, now.Add(2*time.Hour))
	require.NotEmpty(t, reason)

	// The author voting on their own poll
	author := user.ActivityPubURL()
	activity, object = voteActivity(author, author, author+"/votes/1", "Coffee")
	_, reason = validateRemoteVote(&stream, &user, activity, object, now)
	require.NotEmpty(t, reason)

	// A poll that belongs to someone else's inbox
	stranger := model.NewUser()
	activity, object = voteActivity(voter, voter, voter+"#votes/1", "Coffee")
	_, reason = validateRemoteVote(&stream, &stranger, activity, object, now)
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
