package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

/******************************************
 * Unaccepted ActivityPub Follows
 *
 * A remote server keeps a follower only once our inbox has taken
 * its Accept.  buzzrelay (relay.fedi.buzz) sends that Accept once,
 * with a 5-second timeout and no retry, and forgets the follower
 * when it fails.  Before this change the Following still read as
 * SUCCESS here, and nothing ever sent the Follow again, so a single
 * lost Accept meant that no relayed post ever arrived.
 ******************************************/

// relayActor returns an actor document shaped like buzzrelay's: a Service whose inbox is its own id
func relayActor() streams.Document {

	const id = "https://relay.example/tag/fediverse"

	return streams.NewDocument(mapof.Any{
		vocab.PropertyType:  vocab.ActorTypeService,
		vocab.PropertyID:    id,
		vocab.PropertyInbox: id,
		vocab.PropertyEndpoints: mapof.Any{
			"sharedInbox": "https://relay.example/instance/relay.example",
		},
	})
}

// unacceptedFollowing returns a Following of the relay actor whose Accept never arrived: Connect
// sent its Follow at sentAt, and a poll then marked it SUCCESS without setting a method
func unacceptedFollowing(sentAt int64) model.Following {

	following := model.NewFollowing()
	following.FollowingID = primitive.NewObjectID()
	following.UserID = primitive.NewObjectID()
	following.URL = "https://relay.example/tag/fediverse"
	following.ProfileURL = "https://relay.example/tag/fediverse"
	following.Status = model.FollowingStatusSuccess
	following.LastPolled = sentAt
	following.CreateDate = sentAt * 1000 // journal dates are milliseconds

	return following
}

// newAcceptTestService returns a Following service on a public host, and a session whose
// post-commit spool collects the tasks it publishes
func newAcceptTestService() (*Following, followerSession, *postcommit.Tasks) {

	outboxService := NewOutbox()

	service := NewFollowing()
	service.host = "https://emissary.example"
	service.hostname = "emissary.example"
	service.outboxService = &outboxService
	service.deliveries = newFakeDeliveries()

	tasks := postcommit.NewTasks()
	session := followerSession{ctx: postcommit.WithContext(context.Background(), tasks)}

	return &service, session, tasks
}

// TestFollowing_AwaitingAccept pins which follows a poll treats as never accepted
func TestFollowing_AwaitingAccept(t *testing.T) {

	const now = int64(1_800_000_000)
	const day = int64(24 * 60 * 60)

	service, _, _ := newAcceptTestService()
	actor := relayActor()

	// The relay never answered, and a day has passed since the Follow went out
	unaccepted := unacceptedFollowing(now - day)
	require.True(t, service.AwaitingAccept(&unaccepted, &actor, now))

	// An Accept arrived, so inbox_AcceptFollow set the ActivityPub method
	accepted := unacceptedFollowing(now - day)
	accepted.Method = model.FollowingMethodActivityPub
	require.False(t, service.AwaitingAccept(&accepted, &actor, now))

	// RULE: the first poll runs moments after Connect, before any Accept could arrive
	fresh := unacceptedFollowing(now - 5)
	require.False(t, service.AwaitingAccept(&fresh, &actor, now))

	// The grace period is the boundary
	edge := unacceptedFollowing(now - followAcceptGrace)
	require.True(t, service.AwaitingAccept(&edge, &actor, now))

	// An RSS feed or other polled source has no inbox, and is never sent a Follow
	feed := streams.NewDocument(mapof.Any{vocab.PropertyType: vocab.ActorTypePerson, vocab.PropertyID: "https://blog.example/feed"})
	polled := unacceptedFollowing(now - day)
	polled.Method = model.FollowingMethodPoll
	require.False(t, service.AwaitingAccept(&polled, &feed, now))

	// A declined request falls back to polling and is never sent again, whatever its age
	declined := unacceptedFollowing(now - day)
	declined.Method = model.FollowingMethodPoll
	require.False(t, service.AwaitingAccept(&declined, &actor, now))

	// RULE: re-sends stop once the follow is older than the window, so a server that never
	// answers is not sent a signed Follow on every poll forever
	last := unacceptedFollowing(now - day)
	last.CreateDate = (now - followResendWindow) * 1000
	require.True(t, service.AwaitingAccept(&last, &actor, now))

	expired := unacceptedFollowing(now - day)
	expired.CreateDate = (now - followResendWindow - 1) * 1000
	require.False(t, service.AwaitingAccept(&expired, &actor, now))

	// RULE: like ConnectPushService, a public server never sends a Follow to a local actor
	local := unacceptedFollowing(now - day)
	local.ProfileURL = "http://localhost:8080/tag/fediverse"
	require.False(t, service.AwaitingAccept(&local, &actor, now))
}

// TestFollowing_ResendUnacceptedFollow confirms that a poll re-sends the original Follow, post-commit,
// to the actor that never accepted it
func TestFollowing_ResendUnacceptedFollow(t *testing.T) {

	const now = int64(1_800_000_000)

	service, session, tasks := newAcceptTestService()
	actor := relayActor()
	following := unacceptedFollowing(now - 24*60*60)

	require.True(t, service.ResendUnacceptedFollow(session, &following, &actor, now))

	queued := tasks.Drain()
	require.Len(t, queued, 1)
	require.Equal(t, sender.OutboxSendToAllRecipients, queued[0].Name)

	follow := queued[0].Arguments
	require.Equal(t, vocab.ActivityTypeFollow, follow.GetString(vocab.PropertyType))

	// RULE: the same id that Connect sent, so the Accept that answers it still names this record
	require.Equal(t, service.ActivityPubID(&following), follow.GetString(vocab.PropertyID))
	require.Equal(t, "https://emissary.example/@"+following.UserID.Hex(), follow.GetString(vocab.PropertyActor))
	require.Equal(t, actor.ID(), follow.GetString(vocab.PropertyObject))
	require.Equal(t, []string{actor.ID()}, follow[vocab.PropertyTo])
}

// TestFollowing_ResendUnacceptedFollow_Accepted confirms that an accepted follow is never sent again
func TestFollowing_ResendUnacceptedFollow_Accepted(t *testing.T) {

	const now = int64(1_800_000_000)

	service, session, tasks := newAcceptTestService()
	actor := relayActor()
	following := unacceptedFollowing(now - 24*60*60)
	following.Method = model.FollowingMethodActivityPub

	require.False(t, service.ResendUnacceptedFollow(session, &following, &actor, now))
	require.Empty(t, tasks.Drain())
}
