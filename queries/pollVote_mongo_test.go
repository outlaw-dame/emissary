package queries

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against a real MongoDB (the local replica set), because one-ballot-per-voter is
// enforced by a unique index.  They skip when none is reachable.

func newBallot(pollID string, voterURL string, choices ...int) model.PollVote {
	vote := model.NewPollVote()
	vote.PollID = pollID
	vote.VoterURL = voterURL
	vote.Choices = choices
	vote.CreateDate = 1000
	return vote
}

// TestPollVote_ConcurrentBallotsCountOnce is sixteen servers receiving the same voter's ballot at once
func TestPollVote_ConcurrentBallotsCountOnce(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.PollVote(context.Background(), database))
	session := mongodb.NewSession(database)
	collection := session.Collection("PollVote")
	ctx := context.Background()

	var wait sync.WaitGroup
	results := make(chan bool, 16)

	for index := range 16 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			vote := newBallot("poll-1", "https://remote.example/users/alice", index%2)
			inserted, err := PollVoteInsert(ctx, collection, &vote)
			require.NoError(t, err)
			results <- inserted
		}()
	}

	wait.Wait()
	close(results)

	winners := 0
	for inserted := range results {
		if inserted {
			winners++
		}
	}

	require.Equal(t, 1, winners)

	tally, err := PollVoteTally(ctx, collection, "poll-1", 2)
	require.NoError(t, err)
	require.Equal(t, 1, tally.Voters)
	require.Equal(t, 1, tally.Total())
}

// TestPollVote_AddChoiceBuildsOneBallot is a remote voter's anyOf ballot arriving one Note per
// choice, on several servers at once, with redeliveries
func TestPollVote_AddChoiceBuildsOneBallot(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.PollVote(context.Background(), database))
	session := mongodb.NewSession(database)
	collection := session.Collection("PollVote")
	ctx := context.Background()

	var wait sync.WaitGroup

	for index := range 12 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			vote := newBallot("poll-2", "https://remote.example/users/bob")
			_, err := PollVoteAddChoice(ctx, collection, &vote, index%3)
			require.NoError(t, err)
		}()
	}

	wait.Wait()

	count, err := database.Collection("PollVote").CountDocuments(ctx, bson.M{"pollId": "poll-2"})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	tally, err := PollVoteTally(ctx, collection, "poll-2", 3)
	require.NoError(t, err)
	require.Equal(t, 1, tally.Voters)
	require.Equal(t, []int{1, 1, 1}, tally.Counts)

	// A redelivery changes nothing
	vote := newBallot("poll-2", "https://remote.example/users/bob")
	changed, err := PollVoteAddChoice(ctx, collection, &vote, 1)
	require.NoError(t, err)
	require.False(t, changed)
}

// TestPollVote_OwnVotesAndLocalVoters reads a local User's ballots, and lists only local voters
func TestPollVote_OwnVotesAndLocalVoters(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.PollVote(context.Background(), database))
	session := mongodb.NewSession(database)
	collection := session.Collection("PollVote")
	ctx := context.Background()

	userID := primitive.NewObjectID()
	local := newBallot("poll-3", "https://local.example/@me", 1)
	local.UserID = userID
	remote := newBallot("poll-3", "https://remote.example/users/carol", 0)

	_, err := PollVoteInsert(ctx, collection, &local)
	require.NoError(t, err)
	_, err = PollVoteInsert(ctx, collection, &remote)
	require.NoError(t, err)

	own, err := PollVoteQueryByUser(ctx, collection, userID, []string{"poll-3", "poll-other"})
	require.NoError(t, err)
	require.Equal(t, []int{1}, own["poll-3"].Choices)

	voters, err := PollVoteLocalVoters(ctx, collection, "poll-3")
	require.NoError(t, err)
	require.Equal(t, []primitive.ObjectID{userID}, voters)

	require.NoError(t, PollVoteDeleteByPoll(ctx, collection, "poll-3"))
	tally, err := PollVoteTally(ctx, collection, "poll-3", 2)
	require.NoError(t, err)
	require.Zero(t, tally.Voters)
}

// TestPollClaimClose_OnlyOneCallerWins is the close task running on sixteen servers at once
func TestPollClaimClose_OnlyOneCallerWins(t *testing.T) {

	database := newWatchTestDatabase(t)
	session := mongodb.NewSession(database)
	collection := session.Collection("Stream")
	ctx := context.Background()

	streamID := primitive.NewObjectID()
	_, err := database.Collection("Stream").InsertOne(ctx, bson.M{"_id": streamID, "poll": bson.M{"options": bson.A{"a", "b"}, "endDate": 10}})
	require.NoError(t, err)

	var wait sync.WaitGroup
	results := make(chan bool, 16)

	for range 16 {
		wait.Add(1)
		go func() {
			defer wait.Done()
			claimed, err := PollClaimClose(ctx, collection, streamID, 20)
			require.NoError(t, err)
			results <- claimed
		}()
	}

	wait.Wait()
	close(results)

	winners := 0
	for claimed := range results {
		if claimed {
			winners++
		}
	}

	require.Equal(t, 1, winners)
}
