package service

import (
	"errors"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// fakeDeliveries is the delivery store held in memory, with the same rules as the MongoDB one: a record per
// Following that only its own User can read, a finish that only counts for the newest token, and a finish time that
// only moves forward
type fakeDeliveries struct {
	records map[primitive.ObjectID]*fakeDelivery
	failure error
}

type fakeDelivery struct {
	userID  primitive.ObjectID
	token   string
	queued  int64
	settled int64
}

func newFakeDeliveries() *fakeDeliveries {
	return &fakeDeliveries{records: map[primitive.ObjectID]*fakeDelivery{}}
}

func (store *fakeDeliveries) record(userID primitive.ObjectID, followingID primitive.ObjectID) *fakeDelivery {
	if store.records[followingID] == nil {
		store.records[followingID] = &fakeDelivery{userID: userID}
	}
	return store.records[followingID]
}

func (store *fakeDeliveries) queued(_ data.Session, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) error {
	if store.failure != nil {
		return store.failure
	}
	record := store.record(userID, followingID)
	record.token = token
	record.queued = now.UnixMilli()
	return nil
}

func (store *fakeDeliveries) finished(_ data.Session, userID primitive.ObjectID, followingID primitive.ObjectID, token string, now time.Time) (bool, error) {
	if store.failure != nil {
		return false, store.failure
	}
	record := store.records[followingID]
	if token == "" || record == nil || record.userID != userID || record.token != token {
		return false, nil
	}
	record.settled = max(record.settled, now.UnixMilli())
	return true, nil
}

func (store *fakeDeliveries) state(_ data.Session, userID primitive.ObjectID, followingID primitive.ObjectID) (int64, int64, error) {
	if store.failure != nil {
		return 0, 0, store.failure
	}
	record := store.records[followingID]
	if record == nil || record.userID != userID {
		return 0, 0, nil
	}
	return record.queued, record.settled, nil
}

// setDelivery writes a delivery record directly, in Unix seconds, to set up a Follow that went out earlier
func (store *fakeDeliveries) setDelivery(following *model.Following, queued int64, settled int64) {
	store.records[following.FollowingID] = &fakeDelivery{userID: following.UserID, token: "set-up", queued: queued * 1000, settled: settled * 1000}
}

// onlyTask returns the one queued task, and fails if there is not exactly one
func onlyTask(t *testing.T, tasks interface{ Drain() []queue.Task }) queue.Task {
	t.Helper()
	queued := tasks.Drain()
	require.Len(t, queued, 1)
	return queued[0]
}

// TestFollowing_Disconnect_HoldsUndoWhileFollowIsInFlight is the first ordering gap: a Follow whose first delivery
// failed is still being retried, so an Undo sent now could arrive first.  The Undo must wait for the Follow.
func TestFollowing_Disconnect_HoldsUndoWhileFollowIsInFlight(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()
	following.CreateDate = time.Now().Add(-48 * time.Hour).UnixMilli() // old enough for the creation-time delay to be zero

	// The Follow is queued and has not reported an outcome (it failed once and waits for its retry)
	service.sendFollow(session, &following, service.ActivityPubActorID(&following), following.ProfileURL)
	require.Equal(t, sender.OutboxSendToAllRecipients, onlyTask(t, tasks).Name)

	service.Disconnect(session, &following)

	held := onlyTask(t, tasks)
	require.Equal(t, TaskUndoFollow, held.Name, "the Undo must not be sent while the Follow can still arrive")
	require.Equal(t, following.FollowingID.Hex(), held.Arguments.GetString("followingId"))
	require.Equal(t, following.UserID.Hex(), held.Arguments.GetString("userId"))
	require.Equal(t, service.ActivityPubActorID(&following), held.Arguments.GetString("actor"))
}

// TestFollowing_Disconnect_ResumedOldRowHoldsUndo is the second gap: Resume sends a new Follow for a row that is
// months old, and a quick unfollow used to read the row's age and send the Undo with no delay.
func TestFollowing_Disconnect_ResumedOldRowHoldsUndo(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	store := service.deliveries.(*fakeDeliveries)

	following := pendingFollowing()
	following.Status = model.FollowingStatusBlocked
	following.Method = model.FollowingMethodActivityPub
	following.CreateDate = time.Now().Add(-90 * 24 * time.Hour).UnixMilli()

	// Its first Follow was delivered long ago
	long := time.Now().Add(-89 * 24 * time.Hour).Unix()
	store.setDelivery(&following, long, long)

	// Resume sends a fresh Follow, then the user unfollows straight away
	service.resendFollowOnResume(session, &following)
	require.Equal(t, sender.OutboxSendToAllRecipients, onlyTask(t, tasks).Name)

	service.Disconnect(session, &following)

	require.Equal(t, TaskUndoFollow, onlyTask(t, tasks).Name)
}

// TestFollowing_Disconnect_ReleasesUndoAfterFollowFinishes walks the whole sequence: held, then released once the
// Follow reports its outcome, with a settle delay after it
func TestFollowing_Disconnect_ReleasesUndoAfterFollowFinishes(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	store := service.deliveries.(*fakeDeliveries)
	following := pendingFollowing()

	service.sendFollow(session, &following, service.ActivityPubActorID(&following), following.ProfileURL)
	tasks.Drain()

	service.Disconnect(session, &following)
	held := onlyTask(t, tasks)
	require.Equal(t, TaskUndoFollow, held.Name)

	// Still in flight: ask to run again later, and send nothing
	result := service.RunUndoFollow(session, held.Arguments)
	require.Equal(t, queue.ResultStatusRequeue, result.Status)
	require.GreaterOrEqual(t, result.Delay, followUndoMinRecheck)
	require.Empty(t, tasks.Drain())

	// The Follow is delivered
	require.NoError(t, service.FollowDelivered(session, service.ActivityPubID(&following), store.records[following.FollowingID].token))

	result = service.RunUndoFollow(session, held.Arguments)
	require.Equal(t, queue.ResultStatusSuccess, result.Status)

	undo := onlyTask(t, tasks)
	require.Equal(t, sender.OutboxSendToAllRecipients, undo.Name)
	require.Equal(t, vocab.ActivityTypeUndo, undo.Arguments.GetString(vocab.PropertyType))

	// It goes out after the settle time, not at once
	require.WithinDuration(t, time.Now().Add(time.Duration(followUndoSettle)*time.Second), time.Unix(undo.StartDate, 0), 2*time.Second)

	// The Undo names the same Follow that was sent
	follow, ok := undo.Arguments[vocab.PropertyObject].(mapof.Any)
	require.True(t, ok)
	require.Equal(t, service.ActivityPubID(&following), follow.GetString(vocab.PropertyID))
}

// TestFollowing_Disconnect_UndoNeverWaitsForever pins the escape hatch: when nothing ever reports the Follow, the
// Undo goes anyway, so an unfollow cannot stay undelivered
func TestFollowing_Disconnect_UndoNeverWaitsForever(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()

	service.sendFollow(session, &following, service.ActivityPubActorID(&following), following.ProfileURL)
	tasks.Drain()
	service.Disconnect(session, &following)
	held := onlyTask(t, tasks)

	// Held for just under the limit: still waiting
	args := mapof.Any{}
	for key, value := range held.Arguments {
		args[key] = value
	}

	args["since"] = time.Now().Unix() - followUndoMaxHold + 60
	require.Equal(t, queue.ResultStatusRequeue, service.RunUndoFollow(session, args).Status)
	require.Empty(t, tasks.Drain())

	// Held past the limit: the Undo is queued
	args["since"] = time.Now().Unix() - followUndoMaxHold - 1
	require.Equal(t, queue.ResultStatusSuccess, service.RunUndoFollow(session, args).Status)
	require.Equal(t, vocab.ActivityTypeUndo, onlyTask(t, tasks).Arguments.GetString(vocab.PropertyType))
}

// TestFollowing_Disconnect_UnreadableStateStillSendsUndo covers a database that will not answer.  The Undo is held, and
// once the limit has passed it goes without the answer.
func TestFollowing_Disconnect_UnreadableStateStillSendsUndo(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	store := service.deliveries.(*fakeDeliveries)
	following := pendingFollowing()

	store.failure = errors.New("database down")
	service.Disconnect(session, &following)
	held := onlyTask(t, tasks)
	require.Equal(t, TaskUndoFollow, held.Name, "an unreadable state must hold the Undo, not send it first")

	// Early on, it asks to be run again
	result := service.RunUndoFollow(session, held.Arguments)
	require.Equal(t, queue.ResultStatusRequeue, result.Status)
	require.Empty(t, tasks.Drain())

	// Past the limit it goes without knowing
	args := mapof.Any{}
	for key, value := range held.Arguments {
		args[key] = value
	}
	args["since"] = time.Now().Unix() - followUndoMaxHold - 1
	require.Equal(t, queue.ResultStatusSuccess, service.RunUndoFollow(session, args).Status)
	require.Equal(t, vocab.ActivityTypeUndo, onlyTask(t, tasks).Arguments.GetString(vocab.PropertyType))
}

// TestFollowing_RunUndoFollow_UnreadableStateNeverErrors is the third gap.  A task that returns queue.Error is given
// up on after eight tries (about four hours), and nothing picks it up then, so the unfollow would be lost before
// its six hour ceiling.  Whatever the age of the held Undo, an unreadable state must never come back as an Error or
// a Failure, and the Undo must go out by the ceiling.
func TestFollowing_RunUndoFollow_UnreadableStateNeverErrors(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	store := service.deliveries.(*fakeDeliveries)
	following := pendingFollowing()

	store.failure = errors.New("database down")
	service.Disconnect(session, &following)
	held := onlyTask(t, tasks)

	now := time.Now().Unix()

	// Look at it as it ages, from new up to the ceiling, past the point where an Error would have been abandoned
	for _, age := range []int64{0, 60, 600, 3600, 4*3600 + 20*60, 5 * 3600, followUndoMaxHold - 60} {

		args := mapof.Any{}
		for key, value := range held.Arguments {
			args[key] = value
		}
		args["since"] = now - age

		result := service.RunUndoFollow(session, args)

		require.Equal(t, queue.ResultStatusRequeue, result.Status, "age %d", age)
		require.NoError(t, result.Error, "age %d", age)
		require.Equal(t, undoRecheckDelay(age), result.Delay, "age %d", age)
		require.Empty(t, tasks.Drain(), "age %d: nothing is sent while there is time left", age)
	}

	// At the ceiling the Undo is sent anyway
	args := mapof.Any{}
	for key, value := range held.Arguments {
		args[key] = value
	}
	args["since"] = now - followUndoMaxHold

	require.Equal(t, queue.ResultStatusSuccess, service.RunUndoFollow(session, args).Status)
	require.Equal(t, vocab.ActivityTypeUndo, onlyTask(t, tasks).Arguments.GetString(vocab.PropertyType))
}

// TestFollowing_SendFollow_TokenOverlap is the second gap: the same Following sent twice under one activity id.
// The report of the older send must not release an Undo that is waiting on the newer one.
func TestFollowing_SendFollow_TokenOverlap(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()
	followID := service.ActivityPubID(&following)

	send := func() string {
		service.sendFollow(session, &following, service.ActivityPubActorID(&following), following.ProfileURL)
		task := onlyTask(t, tasks)
		require.Equal(t, followID, task.Arguments.GetString(vocab.PropertyID))
		token := task.Arguments.GetString(FollowDeliveryTokenProperty)
		require.NotEmpty(t, token, "every Follow carries the token of its send")
		return token
	}

	first := send()
	second := send()
	require.NotEqual(t, first, second)

	// The older send reports in: the newer Follow is still on its way
	require.NoError(t, service.FollowDelivered(session, followID, first))

	service.Disconnect(session, &following)
	held := onlyTask(t, tasks)
	require.Equal(t, TaskUndoFollow, held.Name)
	require.Equal(t, queue.ResultStatusRequeue, service.RunUndoFollow(session, held.Arguments).Status)

	// The newer send reports in, and the Undo is released
	require.NoError(t, service.FollowDelivered(session, followID, second))
	require.Equal(t, queue.ResultStatusSuccess, service.RunUndoFollow(session, held.Arguments).Status)
	require.Equal(t, vocab.ActivityTypeUndo, onlyTask(t, tasks).Arguments.GetString(vocab.PropertyType))
}

// TestFollowing_FollowDelivered_WithoutTokenSettlesNothing covers a Follow queued before tokens existed: its report
// has no token, and must neither settle anything nor fail
func TestFollowing_FollowDelivered_WithoutTokenSettlesNothing(t *testing.T) {

	service, session, tasks := newAcceptTestService()
	following := pendingFollowing()

	service.sendFollow(session, &following, service.ActivityPubActorID(&following), following.ProfileURL)
	tasks.Drain()

	require.NoError(t, service.FollowDelivered(session, service.ActivityPubID(&following), ""))

	service.Disconnect(session, &following)
	require.Equal(t, TaskUndoFollow, onlyTask(t, tasks).Name)
}

// TestFollowing_Disconnect_UndoTiming covers a Follow that already finished: an old one is undone at once, a recent
// one after the settle time, and a row with no record (made before delivery was tracked) at once
func TestFollowing_Disconnect_UndoTiming(t *testing.T) {

	cases := []struct {
		name    string
		settled func() int64
		wait    time.Duration
	}{
		{name: "finished long ago", settled: func() int64 { return time.Now().Add(-time.Hour).Unix() }, wait: 0},
		{name: "finished a moment ago", settled: func() int64 { return time.Now().Unix() }, wait: time.Duration(followUndoSettle) * time.Second},
		{name: "finished ten seconds ago", settled: func() int64 { return time.Now().Unix() - 10 }, wait: time.Duration(followUndoSettle-10) * time.Second},
		{name: "never tracked", settled: func() int64 { return 0 }, wait: 0},
	}

	for _, test := range cases {
		t.Run(test.name, func(t *testing.T) {

			service, session, tasks := newAcceptTestService()
			store := service.deliveries.(*fakeDeliveries)
			following := pendingFollowing()

			if settled := test.settled(); settled > 0 {
				store.setDelivery(&following, settled-1, settled)
			}

			service.Disconnect(session, &following)

			undo := onlyTask(t, tasks)
			require.Equal(t, sender.OutboxSendToAllRecipients, undo.Name)
			require.Equal(t, vocab.ActivityTypeUndo, undo.Arguments.GetString(vocab.PropertyType))
			require.WithinDuration(t, time.Now().Add(test.wait), time.Unix(undo.StartDate, 0), 2*time.Second)
		})
	}
}

// TestFollowing_RunUndoFollow_RefusesBrokenTask makes sure a task with nothing to undo fails for good, rather than
// being retried forever
func TestFollowing_RunUndoFollow_RefusesBrokenTask(t *testing.T) {

	service, session, _ := newAcceptTestService()
	good := mapof.Any{
		"actor":       "https://emissary.example/@x",
		"userId":      primitive.NewObjectID().Hex(),
		"followingId": primitive.NewObjectID().Hex(),
		"follow":      mapof.Any{"id": "x"},
		"since":       time.Now().Unix(),
	}

	for _, drop := range []string{"userId", "followingId", "follow"} {
		args := mapof.Any{}
		for key, value := range good {
			if key != drop {
				args[key] = value
			}
		}

		require.Equal(t, queue.ResultStatusFailure, service.RunUndoFollow(session, args).Status, drop)
	}
}

// TestFollowing_ParseActivityPubID checks that the id of a Follow reads back to the same two ids, and that nothing
// else is accepted
func TestFollowing_ParseActivityPubID(t *testing.T) {

	service, _, _ := newAcceptTestService()
	following := pendingFollowing()

	userID, followingID, ok := service.ParseActivityPubID(service.ActivityPubID(&following))
	require.True(t, ok)
	require.Equal(t, following.UserID, userID)
	require.Equal(t, following.FollowingID, followingID)

	for _, id := range []string{
		"",
		"https://other.example/@" + following.UserID.Hex() + "/pub/following/" + following.FollowingID.Hex(),
		service.host + "/@" + following.UserID.Hex(),
		service.host + "/@nothex/pub/following/" + following.FollowingID.Hex(),
		service.host + "/@" + following.UserID.Hex() + "/pub/following/nothex",
		service.host + "/relay/subscription/abc",
	} {
		_, _, ok := service.ParseActivityPubID(id)
		require.False(t, ok, id)
	}
}

// TestFollowing_FollowDelivered_IgnoresOtherIDs makes sure a Follow that is not ours to track writes nothing
func TestFollowing_FollowDelivered_IgnoresOtherIDs(t *testing.T) {

	service, session, _ := newAcceptTestService()
	store := service.deliveries.(*fakeDeliveries)

	require.NoError(t, service.FollowDelivered(session, "https://relay.example/follow/1", "token"))
	require.Empty(t, store.records)
}

func TestUndoSettleDelay(t *testing.T) {

	const now = int64(1_800_000_000)

	require.Equal(t, int64(0), undoSettleDelay(0, now), "no record means nothing to wait for")
	require.Equal(t, followUndoSettle, undoSettleDelay(now, now))
	require.Equal(t, followUndoSettle-10, undoSettleDelay(now-10, now))
	require.Equal(t, int64(0), undoSettleDelay(now-followUndoSettle, now))
	require.Equal(t, int64(0), undoSettleDelay(now-3600, now))
	require.Equal(t, followUndoSettle, undoSettleDelay(now+3600, now), "clock skew must not stretch the wait")
}

func TestUndoRecheckDelay(t *testing.T) {

	require.Equal(t, followUndoMinRecheck, undoRecheckDelay(0))
	require.Equal(t, followUndoMinRecheck, undoRecheckDelay(-5))
	require.Equal(t, 2*time.Minute, undoRecheckDelay(240))
	require.Equal(t, followUndoMaxRecheck, undoRecheckDelay(followUndoMaxHold))
}
