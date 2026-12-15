package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests move accounts on Recommends lists against the local replica set, with httptest servers standing
// in for the accounts' own servers.  FollowMove is given a move it is told is verified, so the tests of what it
// does with each list do not depend on the fake servers; FollowMoveRun and VerifyMove cover the verification.

// moveWorld is a reader harness with the Recommendation service wired to read accounts and to see a
// transaction's tasks
type moveWorld struct {
	*hookWorld
	actors moveActors
}

func newMoveWorld(t *testing.T) *moveWorld {

	t.Helper()

	world := &moveWorld{hookWorld: newHookWorld(t), actors: newMoveActors(t)}

	require.NoError(t, indexsync.Recommendation(context.Background(), world.database))

	world.recommendation.userService.host = suggestionTestHost // so a local actor's address is read as local
	world.recommendation.outboxService = &Outbox{}
	world.recommendation.notificationService = &Notification{ruleService: &Rule{}, host: suggestionTestHost}
	world.recommendation.appClient = func() streams.Client { return moveClient{} }

	return world
}

// rows returns an owner's live rows for one account
func (world *moveWorld) rows(ownerID primitive.ObjectID, actorID string) []model.Recommendation {

	world.t.Helper()

	rows, err := world.recommendation.Query(world.plainSession(), exp.Equal("userId", ownerID).AndEqual("actorId", actorID))
	require.NoError(world.t, err)
	return rows
}

// listed puts the old account on an owner's list, with the rank and note given and its consent given
func (world *moveWorld) listed(ownerName string, rank int, note string, changes bson.M) {

	world.t.Helper()

	change := bson.M{"rank": rank, "note": note}

	for key, value := range changes {
		change[key] = value
	}

	world.fixture.member(world.owners[ownerName], world.actors.old, model.FeatureStateAuthorized, change)
}

// follow runs FollowMove for the world's accounts, as the task does once the move has been verified
func (world *moveWorld) follow() (primitive.ObjectID, error) {
	session, _ := world.session()
	return world.recommendation.FollowMove(session, world.actors.old, world.actors.new, primitive.NilObjectID)
}

// willConsent stores a profile for the new account that lets the public feature it, so a new row is asked
func (world *moveWorld) willConsent() {
	world.fixture.profile(world.actors.new, bson.M{"canFeature": true})
}

// members returns the accounts an owner's Collection carries right now
func (world *moveWorld) members(ownerName string) []string {

	world.t.Helper()

	owner := model.NewUser()
	require.NoError(world.t, world.recommendation.userService.LoadByID(world.plainSession(), world.owners[ownerName], &owner))

	items, ok, err := world.recommendation.AuthorizedMembers(world.plainSession(), &owner)
	require.NoError(world.t, err)
	require.True(world.t, ok)

	result := make([]string, 0, len(items))

	for _, item := range items {
		result = append(result, item.ActorID)
	}

	return result
}

// TestRecommendationFollowMove_ReplacesTheRowAndAsksAgain moves an account named on two lists.  Each list keeps
// the row's rank and note; the new row is asked for its consent (the old account's is not carried over), so
// neither Collection carries the new account until it answers, and neither carries the old one at all.
func TestRecommendationFollowMove_ReplacesTheRowAndAsksAgain(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.owner("other")
	world.owner("bystander")
	world.owner("walkedAway")
	world.willConsent()
	world.fixture.profile(world.actors.old, nil)

	// Other lists' dealings with the new account are theirs alone: one has it, one was left by it
	world.fixture.member(world.owners["bystander"], world.actors.new, model.FeatureStateAuthorized, bson.M{"note": "theirs"})
	world.fixture.member(world.owners["walkedAway"], world.actors.new, model.FeatureStateRefused, bson.M{"removedDate": 4})

	world.listed("paper", 3, "Sharp on cities", nil)
	world.listed("other", 7, "", nil)
	world.fixture.member(world.owners["paper"], "https://remote.example/users/neighbor", model.FeatureStateAuthorized, bson.M{"rank": 1})
	world.fixture.member(world.owners["bystander"], "https://remote.example/users/neighbor", model.FeatureStateAuthorized, nil)
	world.fixture.profile("https://remote.example/users/neighbor", nil)

	require.Contains(t, world.members("paper"), world.actors.old)

	next, err := world.follow()
	require.NoError(t, err)
	require.True(t, next.IsZero())

	for ownerName, rank := range map[string]int{"paper": 3, "other": 7} {

		ownerID := world.owners[ownerName]
		require.Empty(t, world.rows(ownerID, world.actors.old), ownerName)

		moved := world.rows(ownerID, world.actors.new)
		require.Len(t, moved, 1, ownerName)
		require.Equal(t, rank, moved[0].Rank, "the rank is kept")
		require.Equal(t, model.FeatureStatePending, moved[0].FeatureState, "consent is asked for again")
		require.Empty(t, moved[0].FeatureAuthorization, "the old account's consent is not carried")
		require.NotEmpty(t, moved[0].FeatureRequestID)
		require.NotContains(t, world.members(ownerName), world.actors.new, "not carried until it answers")
		require.NotContains(t, world.members(ownerName), world.actors.old)
	}

	require.Equal(t, "Sharp on cities", world.rows(world.owners["paper"], world.actors.new)[0].Note, "the note is kept")

	// Nobody else's rows changed
	require.Equal(t, []string{"https://remote.example/users/neighbor"}, world.members("paper"))
	require.ElementsMatch(t, []string{"https://remote.example/users/neighbor", world.actors.new}, world.members("bystander"))
	require.Equal(t, "theirs", world.rows(world.owners["bystander"], world.actors.new)[0].Note)
	require.Len(t, world.rows(world.owners["bystander"], world.actors.new), 1)
	require.Equal(t, int64(4), world.rows(world.owners["walkedAway"], world.actors.new)[0].RemovedDate)
}

// TestRecommendationFollowMove_RunTwiceChangesNothing pins that a repeat leaves one row per list
func TestRecommendationFollowMove_RunTwiceChangesNothing(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.willConsent()
	world.listed("paper", 2, "n", nil)

	_, err := world.follow()
	require.NoError(t, err)
	first := world.rows(world.owners["paper"], world.actors.new)
	require.Len(t, first, 1)

	_, err = world.follow()
	require.NoError(t, err)

	again := world.rows(world.owners["paper"], world.actors.new)
	require.Len(t, again, 1)
	require.Equal(t, first[0].RecommendationID, again[0].RecommendationID, "the new row was not rewritten")
	require.Equal(t, first[0].FeatureRequestID, again[0].FeatureRequestID, "and not asked a second time")
	require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
}

// TestRecommendationFollowMove_FinishesAfterACrash starts from what a crash between the two writes leaves: the
// new row written, the old one still there.  The next run only removes the old one, and the new row stays as it was.
func TestRecommendationFollowMove_FinishesAfterACrash(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.listed("paper", 2, "n", nil)
	world.fixture.member(world.owners["paper"], world.actors.new, model.FeatureStatePending, bson.M{"rank": 2, "featureRequestId": "https://local.example/asked"})

	before := world.rows(world.owners["paper"], world.actors.new)
	require.Len(t, before, 1)

	_, err := world.follow()
	require.NoError(t, err)

	require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
	after := world.rows(world.owners["paper"], world.actors.new)
	require.Len(t, after, 1)
	require.Equal(t, before[0].RecommendationID, after[0].RecommendationID)
	require.Equal(t, "https://local.example/asked", after[0].FeatureRequestID, "the request already sent is the one kept")
}

// TestRecommendationFollowMove_LeavesWhatItMustNotTouch covers the lists where nothing is to be added
func TestRecommendationFollowMove_LeavesWhatItMustNotTouch(t *testing.T) {

	t.Run("OldAccountRemovedItselfSoTheTombstoneStaysAndNothingIsAdded", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 1, "", bson.M{"removedDate": 5})

		_, err := world.follow()
		require.NoError(t, err)

		rows := world.rows(world.owners["paper"], world.actors.old)
		require.Len(t, rows, 1)
		require.Equal(t, int64(5), rows[0].RemovedDate)
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new))
	})

	t.Run("NewAccountAlreadyListedLeavesOneRow", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 4, "old note", nil)
		world.fixture.member(world.owners["paper"], world.actors.new, model.FeatureStateAuthorized, bson.M{"rank": 1, "note": "mine"})

		_, err := world.follow()
		require.NoError(t, err)

		require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
		rows := world.rows(world.owners["paper"], world.actors.new)
		require.Len(t, rows, 1)
		require.Equal(t, "mine", rows[0].Note, "the owner's own row is not overwritten")
		require.Equal(t, model.FeatureStateAuthorized, rows[0].FeatureState)
	})

	t.Run("NewAccountRemovedItselfFromThatListSoItIsNotAddedBack", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 4, "", nil)
		world.fixture.member(world.owners["paper"], world.actors.new, model.FeatureStateRefused, bson.M{"removedDate": 9})

		_, err := world.follow()
		require.NoError(t, err)

		require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
		rows := world.rows(world.owners["paper"], world.actors.new)
		require.Len(t, rows, 1)
		require.Equal(t, int64(9), rows[0].RemovedDate)
		require.Empty(t, world.members("paper"))
	})

	t.Run("NewAccountLeftAndTheOwnerClearedItFromViewButItStillCounts", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.owner("other")
		world.listed("paper", 4, "", nil)
		world.listed("other", 4, "", nil)

		// Each owner's own record of the new account's departure is the only one that counts for that owner
		world.fixture.member(world.owners["paper"], world.actors.new, model.FeatureStateRefused, bson.M{"removedDate": 9, "deleteDate": 11})

		_, err := world.follow()
		require.NoError(t, err)

		require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new), "not added back")
		require.Empty(t, world.rows(world.owners["other"], world.actors.old))
		require.Len(t, world.rows(world.owners["other"], world.actors.new), 1, "another list is not held back by it")
	})

	t.Run("NewAccountRefusesToBeRecommendedSoTheOldRowStays", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 4, "", nil)
		world.fixture.profile(world.actors.new, bson.M{"discoverable": false})

		_, err := world.follow()
		require.NoError(t, err)

		require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1, "nothing is lost")
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new))
	})

	t.Run("OwnerStoppedBeingAPublicationSoTheOldRowStays", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		_, err := world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": world.owners["paper"]}, bson.M{"$set": bson.M{"accountType": model.AccountTypeStandard}})
		require.NoError(t, err)
		world.listed("paper", 4, "", nil)

		_, err = world.follow()
		require.NoError(t, err)

		require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1)
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new))
	})

	t.Run("OwnerThatDoesNotExistIsSkipped", func(t *testing.T) {
		world := newMoveWorld(t)
		world.fixture.member(primitive.NewObjectID(), world.actors.old, model.FeatureStateAuthorized, nil)

		_, err := world.follow()
		require.NoError(t, err)
		require.Empty(t, world.rows(primitive.NewObjectID(), world.actors.new))
	})
}

// TestRecommendationFollowMove_RefusesNonsense pins that the old and new account must differ and be addresses
func TestRecommendationFollowMove_RefusesNonsense(t *testing.T) {

	world := newMoveWorld(t)
	session, _ := world.session()
	old := world.actors.old

	for _, pair := range [][2]string{{old, old}, {old, "javascript:alert(1)"}, {"", old}, {old, ""}} {
		_, err := world.recommendation.FollowMove(session, pair[0], pair[1], primitive.NilObjectID)
		require.True(t, derp.IsBadRequest(err), "%v", pair)
	}
}

// TestRecommendationFollowMove_PagesWithinTheCap pins that one run moves at most the cap, names where to go on,
// and that the runs together move every list exactly once
func TestRecommendationFollowMove_PagesWithinTheCap(t *testing.T) {

	world := newMoveWorld(t)
	world.willConsent()

	previous := recommendationMoveMaxRows
	recommendationMoveMaxRows = 2
	t.Cleanup(func() { recommendationMoveMaxRows = previous })

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		world.owner(name)
		world.listed(name, 1, "", nil)
	}

	session, _ := world.session()
	after := primitive.NilObjectID
	runs := 0

	for {
		next, err := world.recommendation.FollowMove(session, world.actors.old, world.actors.new, after)
		require.NoError(t, err)
		runs++
		require.LessOrEqual(t, runs, 4, "the runs must end")

		left, err := world.recommendation.Count(world.plainSession(), exp.Equal("actorId", world.actors.old))
		require.NoError(t, err)
		require.GreaterOrEqual(t, left, int64(5-2*runs), "a run moves at most the cap")

		if next.IsZero() {
			break
		}

		after = next
	}

	require.Equal(t, 3, runs)

	for name, ownerID := range world.owners {
		require.Empty(t, world.rows(ownerID, world.actors.old), name)
		require.Len(t, world.rows(ownerID, world.actors.new), 1, name)
	}
}

// TestRecommendationFollowMoveRun_OnlyAVerifiedMoveActs runs the whole task body against the fake servers: a real
// move replaces the row, and each way of forging one changes nothing
func TestRecommendationFollowMoveRun_OnlyAVerifiedMoveActs(t *testing.T) {

	unchanged := func(t *testing.T, world *moveWorld) {
		t.Helper()
		require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1)
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new))
	}

	run := func(world *moveWorld) error {
		session, _ := world.session()
		return world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, recommendationMoveMaxRetries)
	}

	t.Run("RealMove", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "note", nil)

		require.NoError(t, run(world))
		require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
		require.Len(t, world.rows(world.owners["paper"], world.actors.new), 1)
	})

	// The new account is a User of this server: its document is the one User.GetJSONLD publishes
	t.Run("RealMoveToAUserThatListsTheOldAccount", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "note", nil)

		target := localUser(world.actors.new)
		target.AlsoKnownAs = []string{world.actors.old}
		world.actors.fed.serve("/users/new", onTheWire(t, target))

		require.NoError(t, run(world))
		require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
		require.Len(t, world.rows(world.owners["paper"], world.actors.new), 1)
	})

	t.Run("UserThatDoesNotListTheOldAccountMovesNothing", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "", nil)

		world.actors.fed.serve("/users/new", onTheWire(t, localUser(world.actors.new)))

		require.True(t, derp.IsForbidden(run(world)))
		unchanged(t, world)
	})

	// An account that lists someone else's address as an alias does not take that account's rows
	t.Run("UserThatListsAVictimWhoNeverMovedMovesNothing", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "", nil)

		world.actors.serveOld("")
		attacker := localUser(world.actors.new)
		attacker.AlsoKnownAs = []string{world.actors.old}
		world.actors.fed.serve("/users/new", onTheWire(t, attacker))

		require.True(t, derp.IsForbidden(run(world)))
		unchanged(t, world)
	})

	t.Run("OnlyTheOldAccountSaysSo", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "", nil)
		world.actors.serveNew("")

		require.True(t, derp.IsForbidden(run(world)))
		unchanged(t, world)
	})

	t.Run("OnlyTheNewAccountSaysSo", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "", nil)
		world.actors.serveOld("")

		require.True(t, derp.IsForbidden(run(world)))
		unchanged(t, world)
	})

	t.Run("NewAccountMovedOnToAnAccountThatDoesNotAgree", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "", nil)
		world.actors.fed.serve("/users/new", map[string]any{"id": world.actors.new, "type": "Person", "alsoKnownAs": []string{world.actors.old}, "movedTo": world.actors.fed.actorID("third")})
		world.actors.fed.serve("/users/third", map[string]any{"id": world.actors.fed.actorID("third"), "type": "Person"})

		require.True(t, derp.IsForbidden(run(world)))
		unchanged(t, world)
	})

	t.Run("NewAccountThrottledIsRetriedNotGivenUpOn", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 6, "", nil)
		world.actors.fed.status("/users/new", 429, map[string]string{"Retry-After": "30"})

		err := run(world)
		isThrottled, _ := derp.IsTooManyRequests(err)
		require.True(t, isThrottled, "%v", err)
		unchanged(t, world)
	})

	t.Run("ContinuesWhereItStoppedWhenTheCapIsHit", func(t *testing.T) {
		world := newMoveWorld(t)
		previous := recommendationMoveMaxRows
		recommendationMoveMaxRows = 1
		t.Cleanup(func() { recommendationMoveMaxRows = previous })

		world.owner("paper")
		world.owner("other")
		world.listed("paper", 1, "", nil)
		world.listed("other", 1, "", nil)

		session, spool := world.session()
		require.NoError(t, world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, 0))

		tasks := tasksNamed(spool.Drain(), TaskRecommendationFollowMove)
		require.Len(t, tasks, 1, "one more run is queued")
		require.Equal(t, world.actors.old, tasks[0].Arguments.GetString("actorId"))
		require.NotEmpty(t, tasks[0].Arguments.GetString("after"))
		require.NotEqual(t, TaskRecommendationFollowMove+":"+world.recommendation.hostname()+":"+world.actors.old, tasks[0].Signature, "the follow-up must not collide with the run that queued it")
	})
}

// TestRecommendationFollowMoveRun_ALocalAccountsRecordIsItsAuthority has a local publication move: its own
// record says where, and the new account must still claim it
func TestRecommendationFollowMoveRun_ALocalAccountsRecordIsItsAuthority(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")

	oldID := world.fixture.owner("writer", bson.M{"movedTo": world.actors.new})
	oldActor := suggestionTestHost + "/@writer"
	world.actors.old = oldActor
	world.fixture.member(world.owners["paper"], oldActor, model.FeatureStateAuthorized, bson.M{"rank": 2})
	require.False(t, oldID.IsZero())

	session, _ := world.session()
	world.actors.serveNew(oldActor)
	require.NoError(t, world.recommendation.FollowMoveRun(session, oldActor, primitive.NilObjectID, 0))
	require.Empty(t, world.rows(world.owners["paper"], oldActor))
	require.Len(t, world.rows(world.owners["paper"], world.actors.new), 1)

	// A local account that did not move cannot be moved by what another server publishes
	world = newMoveWorld(t)
	world.owner("paper")
	world.fixture.owner("stayer", nil)
	stayer := suggestionTestHost + "/@stayer"
	world.fixture.member(world.owners["paper"], stayer, model.FeatureStateAuthorized, nil)
	world.actors.serveNew(stayer)

	session, _ = world.session()
	err := world.recommendation.FollowMoveRun(session, stayer, primitive.NilObjectID, 0)
	require.True(t, derp.IsForbidden(err), "%v", err)
	require.Len(t, world.rows(world.owners["paper"], stayer), 1)
}

// TestRecommendation_QueueFollowMove queues only for an account some list names, once for a burst
func TestRecommendation_QueueFollowMove(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.listed("paper", 1, "", nil)

	session, spool := world.session()

	world.recommendation.QueueFollowMove(session, "https://nobody.example/users/x")
	world.recommendation.QueueFollowMove(session, "")
	world.recommendation.QueueFollowMove(session, "not a url")
	require.Empty(t, spool.Drain(), "nobody lists these")

	world.recommendation.QueueFollowMove(session, world.actors.old)
	world.recommendation.QueueFollowMove(session, world.actors.old)

	tasks := tasksNamed(spool.Drain(), TaskRecommendationFollowMove)
	require.Len(t, tasks, 2)
	require.Equal(t, tasks[0].Signature, tasks[1].Signature, "a burst collapses into one task")
	require.Equal(t, map[string]any{"hostname": "local.example", "actorId": world.actors.old}, map[string]any(tasks[0].Arguments), "only the old account is queued")

	// An account that removed itself from every list it was on leaves nothing to move
	_, err := world.database.Collection("Recommendation").UpdateMany(context.Background(), bson.M{"actorId": world.actors.old}, bson.M{"$set": bson.M{"removedDate": 5}})
	require.NoError(t, err)
	world.recommendation.QueueFollowMove(session, world.actors.old)
	require.Empty(t, spool.Drain())
}

// TestRecommendationFollowMoveRun_RefusesAnArgumentThatIsNotAnAddress pins that nothing is fetched for one
func TestRecommendationFollowMoveRun_RefusesAnArgumentThatIsNotAnAddress(t *testing.T) {

	world := newMoveWorld(t)
	session, _ := world.session()

	for _, value := range []string{"", "file:///etc/passwd", "javascript:alert(1)", "/relative/path", "ftp://example.com/x"} {
		err := world.recommendation.FollowMoveRun(session, value, primitive.NilObjectID, 0)
		require.True(t, derp.IsBadRequest(err), value)
	}

	require.Zero(t, world.actors.fed.total(), "no request was made")
}

// TestMoveIsQueuedFromEveryPlaceItIsLearned pins the two places in this package that learn of a move: a read of
// a remote account that says it moved (on every read, so a lost task is queued again), and a save of a local
// User who moved.  Neither queues for an account no list names, and neither queues for one that did not move.
func TestMoveIsQueuedFromEveryPlaceItIsLearned(t *testing.T) {

	t.Run("RemoteAccountThatSaysItMoved", func(t *testing.T) {

		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 1, "", nil)
		require.NoError(t, indexsync.RemoteProfile(context.Background(), world.database))

		profiles := world.remoteProfile()
		session, spool := world.session()

		moved := streams.NewDocument(mapof.Any{"id": world.actors.old, "type": "Person", "movedTo": world.actors.new})

		for range 2 {
			_, err := profiles.RefreshFromActor(session, moved, nil)
			require.NoError(t, err)
			require.Len(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove), 1, "queued on every read that sees the move")
		}

		stayed := streams.NewDocument(mapof.Any{"id": world.actors.old, "type": "Person"})
		_, err := profiles.RefreshFromActor(session, stayed, nil)
		require.NoError(t, err)
		require.Empty(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove))

		unlisted := streams.NewDocument(mapof.Any{"id": "https://remote.example/users/unlisted", "type": "Person", "movedTo": world.actors.new})
		_, err = profiles.RefreshFromActor(session, unlisted, nil)
		require.NoError(t, err)
		require.Empty(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove))
	})

	t.Run("LocalUserWhoMoved", func(t *testing.T) {

		world := newMoveWorld(t)
		world.owner("paper")
		world.fixture.owner("writer", nil)
		world.fixture.member(world.owners["paper"], suggestionTestHost+"/@writer", model.FeatureStateAuthorized, nil)

		users := &User{recommendationService: world.recommendation}
		session, spool := world.session()

		writer := model.NewUser()
		writer.UserID = primitive.NewObjectID()
		writer.ProfileURL = suggestionTestHost + "/@writer"
		writer.AccountType = model.AccountTypeWriter
		writer.IsPublic = true

		users.reconcileSavedCollections(session, &writer)
		require.Empty(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove), "has not moved")

		writer.MovedTo = world.actors.new
		users.reconcileSavedCollections(session, &writer)

		tasks := tasksNamed(spool.Drain(), TaskRecommendationFollowMove)
		require.Len(t, tasks, 1)
		require.Equal(t, writer.ProfileURL, tasks[0].Arguments.GetString("actorId"))
	})
}
