package service

import (
	"bytes"
	"context"
	"strconv"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests pin the guards around the move task's writes: what a delete may touch, where a run resumes, who may
// keep a list, what the run does to the people reading the list, and when a failed check is tried again.  Each one
// fails when the guard it names is taken out.

// TestRecommendation_RetireRowTouchesOnlyItsOwnersRowForThatAccount hands retireRow a row that does not match the
// owner or the account it is told about.  The delete names the row, the owner and the account, so nothing is
// removed unless all three agree.
func TestRecommendation_RetireRowTouchesOnlyItsOwnersRowForThatAccount(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.owner("other")
	world.listed("paper", 1, "", nil)
	world.listed("other", 2, "", nil)

	session := world.plainSession()

	load := func(name string) model.User {
		owner := model.NewUser()
		require.NoError(t, world.recommendation.userService.LoadByID(session, world.owners[name], &owner))
		return owner
	}

	paper, other := load("paper"), load("other")
	paperRow := world.rows(paper.UserID, world.actors.old)[0]
	otherRow := world.rows(other.UserID, world.actors.old)[0]

	// Another owner's row, named by its own id but under the wrong owner: it survives
	require.NoError(t, world.recommendation.retireRow(session, &paper, &otherRow))
	require.Len(t, world.rows(other.UserID, world.actors.old), 1, "another owner's row is not deleted")
	require.Len(t, world.rows(paper.UserID, world.actors.old), 1)

	// The right owner and row id, but a row that names a different account than the one stored: it survives
	wrongAccount := paperRow
	wrongAccount.ActorID = world.actors.fed.actorID("someone-else")
	require.NoError(t, world.recommendation.retireRow(session, &paper, &wrongAccount))
	require.Len(t, world.rows(paper.UserID, world.actors.old), 1, "a row for another account is not deleted")

	// All three agree: it goes, and only it
	require.NoError(t, world.recommendation.retireRow(session, &paper, &paperRow))
	require.Empty(t, world.rows(paper.UserID, world.actors.old))
	require.Len(t, world.rows(other.UserID, world.actors.old), 1)
}

// TestRecommendationFollowMove_ResumesWherePreviousRunStoppedWhenRowsStay has more rows than a run takes, none of
// which can move (the new account refuses to be recommended).  Nothing disappears between runs, so only the
// cursor can carry the runs to the end.
func TestRecommendationFollowMove_ResumesWherePreviousRunStoppedWhenRowsStay(t *testing.T) {

	world := newMoveWorld(t)
	world.fixture.profile(world.actors.new, bson.M{"discoverable": false})

	previous := recommendationMoveMaxRows
	recommendationMoveMaxRows = 2
	t.Cleanup(func() { recommendationMoveMaxRows = previous })

	for _, name := range []string{"a", "b", "c", "d", "e"} {
		world.owner(name)
		world.listed(name, 1, "", nil)
	}

	session, _ := world.session()
	after := primitive.NilObjectID
	seen := map[primitive.ObjectID]bool{}
	runs := 0

	for {
		rows, err := world.recommendation.Query(session, exp.Equal("actorId", world.actors.old).AndGreaterThan("_id", after), option.SortAsc("_id"), option.MaxRows(2))
		require.NoError(t, err)

		for _, row := range rows {
			require.False(t, seen[row.RecommendationID], "a row is not handed out twice")
			seen[row.RecommendationID] = true
		}

		next, err := world.recommendation.FollowMove(session, world.actors.old, world.actors.new, after)
		require.NoError(t, err)
		runs++
		require.LessOrEqual(t, runs, 4, "the runs must reach the end, not start over")

		if next.IsZero() {
			break
		}

		require.Positive(t, bytes.Compare(next[:], after[:]), "the cursor only moves forward")
		after = next
	}

	require.Equal(t, 3, runs, "five rows, two at a time")
	require.Len(t, seen, 5, "every row was reached")

	for name, ownerID := range world.owners {
		require.Len(t, world.rows(ownerID, world.actors.old), 1, name+" keeps its row")
		require.Empty(t, world.rows(ownerID, world.actors.new), name)
	}
}

// TestRecommendationFollowMove_OwnerWhoStoppedPublishingKeepsTheOldRowEvenWhenTheNewOneIsThere covers the path
// that only retires: the new account is already listed, so no add (and none of its checks) runs, and the owner's
// own standing is the only thing between the old row and the delete.
func TestRecommendationFollowMove_OwnerWhoStoppedPublishingKeepsTheOldRowEvenWhenTheNewOneIsThere(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.owner("steady")

	_, err := world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": world.owners["paper"]}, bson.M{"$set": bson.M{"accountType": model.AccountTypeStandard}})
	require.NoError(t, err)

	for _, name := range []string{"paper", "steady"} {
		world.listed(name, 3, "", nil)
		world.fixture.member(world.owners[name], world.actors.new, model.FeatureStateAuthorized, nil)
	}

	_, err = world.follow()
	require.NoError(t, err)

	require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1, "not a publication, so the list is left as it is")
	require.Empty(t, world.rows(world.owners["steady"], world.actors.old), "a publication's list is finished")
}

// TestRecommendationFollowMove_TellsThePeopleReadingTheList checks what a run does after the rows change: an
// owner whose list changed is refreshed (its actor stops featuring the account) and, when someone saved that
// list, queued once to drop the old account's stored posts.  An owner whose list did not change gets neither.
func TestRecommendationFollowMove_TellsThePeopleReadingTheList(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.owner("unsaved")
	world.owner("untouched")
	world.willConsent()
	world.listed("paper", 1, "", nil)
	world.listed("unsaved", 1, "", nil)
	world.fixture.member(world.owners["untouched"], "https://remote.example/users/neighbor", model.FeatureStateAuthorized, nil)
	world.saver("reader")
	world.save("reader", "paper")
	world.save("reader", "untouched")

	// The owners' actors are rebuilt by the real User service.  It has no keys here, so the Update it would
	// federate is not built (and the failure is only reported); the new fingerprint is already stored by then.
	world.recommendation.userService.recommendationService = world.recommendation
	world.recommendation.userService.domainService = &Domain{}
	world.recommendation.userService.keyService = &EncryptionKey{}
	world.recommendation.userService.templateService = &Template{}
	world.recommendation.userService.outbox2Service = &Outbox2{}

	fingerprint := func(name string) string {
		var document struct {
			Fingerprint string `bson:"profileFingerprint"`
		}
		require.NoError(t, world.database.Collection("User").FindOne(context.Background(), bson.M{"_id": world.owners[name]}).Decode(&document))
		return document.Fingerprint
	}

	// A stored User always carries a fingerprint, and the refresh only writes over the one it read
	_, err := world.database.Collection("User").UpdateMany(context.Background(), bson.M{}, bson.M{"$set": bson.M{"profileFingerprint": "before"}})
	require.NoError(t, err)

	session, spool := world.session()
	_, err = world.recommendation.FollowMove(session, world.actors.old, world.actors.new, primitive.NilObjectID)
	require.NoError(t, err)

	queued := make([]string, 0)

	for _, task := range tasksNamed(spool.Drain(), TaskSavedCollectionReconcile) {
		queued = append(queued, task.Arguments.GetString("collectionId"))
	}

	require.Equal(t, []string{world.owners["paper"].Hex()}, queued, "the saved list that changed is reconciled, once")
	require.NotEqual(t, "before", fingerprint("paper"), "the owner's actor was rebuilt")
	require.NotEqual(t, "before", fingerprint("unsaved"), "whether or not anyone saved the list")
	require.Equal(t, "before", fingerprint("untouched"), "a list that did not change is not rebuilt")

	// A second run changes nothing, so it tells nobody
	_, err = world.recommendation.FollowMove(session, world.actors.old, world.actors.new, primitive.NilObjectID)
	require.NoError(t, err)
	require.Empty(t, tasksNamed(spool.Drain(), TaskSavedCollectionReconcile))
}

// TestRecommendationFollowMove_RetiringALocalAccountsRowTakesBackWhatItWasGiven moves a local publication on a
// list.  The stamp it gave the list and the notification the list sent it go with the row, and the new local
// account's own stamp and notification stay.
func TestRecommendationFollowMove_RetiringALocalAccountsRowTakesBackWhatItWasGiven(t *testing.T) {

	world := newMoveWorld(t)
	paperID := world.owner("paper")

	// Accounts are addressed by id in production, which is what the stamp's withdrawal rebuilds the address from
	_, err := world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": paperID}, bson.M{"$set": bson.M{"profileUrl": suggestionTestHost + "/@" + paperID.Hex()}})
	require.NoError(t, err)

	world.localSuccessor("successor")
	successorActor := world.actors.new

	oldID := world.fixture.owner("departed", bson.M{"isDiscoverable": true})
	oldActor := suggestionTestHost + "/@" + oldID.Hex()
	world.actors.old = oldActor

	session := world.plainSession()
	owner := model.NewUser()
	require.NoError(t, world.recommendation.userService.LoadByID(session, world.owners["paper"], &owner))
	departed := world.localUser(oldActor)

	_, err = world.recommendation.insertRow(session, &owner, recommendTarget{ActorID: oldActor, LocalUser: &departed}, "kept", 4)
	require.NoError(t, err)

	stamps := func(userID primitive.ObjectID) int64 {
		count, err := world.database.Collection("FeatureAuthorization").CountDocuments(context.Background(), bson.M{"userId": userID, "collectionId": owner.ActivityPubRecommendsCollectionURL(), "deleteDate": 0})
		require.NoError(t, err)
		return count
	}

	notices := func(userID primitive.ObjectID) int64 {
		count, err := world.database.Collection("Notification").CountDocuments(context.Background(), bson.M{"userId": userID, "deleteDate": 0})
		require.NoError(t, err)
		return count
	}

	require.Equal(t, int64(1), stamps(oldID), "the old account gave the list a stamp")
	require.Equal(t, int64(1), notices(oldID), "and was told it was recommended")

	_, err = world.follow()
	require.NoError(t, err)

	successor := world.localUser(successorActor)

	require.Empty(t, world.rows(owner.UserID, oldActor))
	require.Len(t, world.rows(owner.UserID, successorActor), 1)
	require.Zero(t, stamps(oldID), "the old account's stamp is withdrawn")
	require.Zero(t, notices(oldID), "the old account's notification is retracted")
	require.Equal(t, int64(1), stamps(successor.UserID), "the new account's own stamp stays")
	require.Equal(t, int64(1), notices(successor.UserID), "and so does its notification")
}

// TestRecommendation_QueueFollowMoveRefusesAnAddressThatIsNotAnAccount has rows stored under values that are not
// http(s) addresses (a list may hold whatever an older version or a bad import wrote).  Naming one queues
// nothing, because the task would fetch it.
func TestRecommendation_QueueFollowMoveRefusesAnAddressThatIsNotAnAccount(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")

	junk := []string{"javascript:alert(1)", "file:///etc/passwd", "/relative/path", "ftp://example.com/x", "not a url"}

	for _, value := range junk {
		world.fixture.member(world.owners["paper"], value, model.FeatureStateAuthorized, nil)
	}

	world.listed("paper", 1, "", nil)

	session, spool := world.session()

	for _, value := range junk {
		world.recommendation.QueueFollowMove(session, value)
	}

	require.Empty(t, spool.Drain(), "nothing is queued for a value that is not an account address")

	world.recommendation.QueueFollowMove(session, world.actors.old)
	require.Len(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove), 1, "a real account is")
}

// TestRecommendationFollowMoveRun_ANewAccountThatListsTheOldOneLateIsTriedAgain has the old account publish
// `movedTo` before the new one lists it.  The run ends without changing anything and queues one delayed retry;
// each retry waits longer, and once the new account lists the old one the retry moves the rows.
func TestRecommendationFollowMoveRun_ANewAccountThatListsTheOldOneLateIsTriedAgain(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.listed("paper", 6, "note", nil)
	world.actors.serveNew("") // not listed yet

	var lastDelay int64

	for attempt := 0; attempt < recommendationMoveMaxRetries; attempt++ {

		session, spool := world.session()
		require.NoError(t, world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, attempt), "attempt %d", attempt)

		tasks := tasksNamed(spool.Drain(), TaskRecommendationFollowMove)
		require.Len(t, tasks, 1, "attempt %d queues the next one", attempt)

		task := tasks[0]
		require.Equal(t, attempt+1, task.Arguments.GetInt("attempt"))
		require.Equal(t, world.actors.old, task.Arguments.GetString("actorId"), "only the old account is carried")
		require.Equal(t, world.recommendation.hostname(), task.Arguments.GetString("hostname"))
		require.Contains(t, task.Signature, ":retry:"+strconv.Itoa(attempt+1), "each step has its own signature")
		require.NotEqual(t, TaskRecommendationFollowMove+":"+world.recommendation.hostname()+":"+world.actors.old, task.Signature, "and does not collide with the first run's")

		wait := task.StartDate - task.CreateDate
		base := int64((recommendationMoveRetryBase << attempt).Seconds())
		require.GreaterOrEqual(t, wait, base*8/10-1, "attempt %d waits", attempt)
		require.LessOrEqual(t, wait, base*12/10+1, "attempt %d waits no more than the schedule", attempt)
		require.Greater(t, wait, lastDelay, "each retry waits longer than the one before")
		lastDelay = wait

		require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1, "nothing changed")
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new))
	}

	// The new account lists the old one, and the last retry finds the move agreed
	world.actors.serveNew(world.actors.old)
	session, spool := world.session()
	require.NoError(t, world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, recommendationMoveMaxRetries))
	require.Empty(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove), "done: nothing more is queued")
	require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
	require.Len(t, world.rows(world.owners["paper"], world.actors.new), 1)
}

// TestRecommendationFollowMoveRun_AForgedMoveEndsAndCostsBoundedReads has an account claim a move the other side
// never agrees to.  Every run changes nothing; after the first run and the allowed retries the refusal is final
// (a 403 the queue gives up on), and the total number of reads of each account is bounded.
func TestRecommendationFollowMoveRun_AForgedMoveEndsAndCostsBoundedReads(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.listed("paper", 6, "", nil)
	world.actors.serveNew("") // never lists the old account

	runs := 0
	attempt := 0

	for {
		session, spool := world.session()
		err := world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, attempt)
		runs++
		require.LessOrEqual(t, runs, recommendationMoveMaxRetries+1, "the chain must end")

		tasks := tasksNamed(spool.Drain(), TaskRecommendationFollowMove)

		if err != nil {
			require.True(t, derp.IsForbidden(err), "%v", err)
			require.True(t, derp.IsClientError(err), "a permanent failure for the queue")
			require.Empty(t, tasks, "nothing is queued after the last refusal")
			break
		}

		require.Len(t, tasks, 1)
		attempt = tasks[0].Arguments.GetInt("attempt")
	}

	require.Equal(t, recommendationMoveMaxRetries+1, runs, "the first run and every allowed retry")
	require.Equal(t, recommendationMoveMaxRetries+1, world.actors.fed.hitsFor("/users/old"), "one read of each account per run")
	require.Equal(t, recommendationMoveMaxRetries+1, world.actors.fed.hitsFor("/users/new"))
	require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1, "nothing moved")
	require.Empty(t, world.rows(world.owners["paper"], world.actors.new))

	// A queued argument cannot buy more retries
	session, spool := world.session()
	err := world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, 1000)
	require.True(t, derp.IsForbidden(err), "%v", err)
	require.Empty(t, spool.Drain())
}

// TestRecommendationFollowMoveRun_OtherRefusalsAreNotRetried pins that only the missing back-link is tried again
func TestRecommendationFollowMoveRun_OtherRefusalsAreNotRetried(t *testing.T) {

	for name, change := range map[string]func(actors moveActors){
		"TheOldAccountNeverMoved": func(actors moveActors) { actors.serveOld("") },
		"TheNewAccountIsAnother": func(actors moveActors) {
			actors.fed.serve("/users/new", mapof.Any{"id": actors.fed.actorID("x"), "type": "Person"})
		},
		"TheOldDocumentIsAnothers": func(actors moveActors) {
			actors.fed.serve("/users/old", mapof.Any{"id": actors.fed.actorID("x"), "type": "Person", "movedTo": actors.new})
		},
		"TheNewAccountMovedToItself": func(actors moveActors) {
			actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []string{actors.old}, "movedTo": actors.new})
		},
	} {
		t.Run(name, func(t *testing.T) {
			world := newMoveWorld(t)
			world.owner("paper")
			world.listed("paper", 1, "", nil)
			change(world.actors)

			session, spool := world.session()
			err := world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, 0)
			require.True(t, derp.IsForbidden(err), "%v", err)
			require.Empty(t, spool.Drain())
		})
	}
}
