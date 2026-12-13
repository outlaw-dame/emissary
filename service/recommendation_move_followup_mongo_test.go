package service

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// localSuccessor makes a local publication that consents to being listed and wires the services a move to a
// local account needs.  It returns the new account's address.
func (world *moveWorld) localSuccessor(name string) string {

	world.t.Helper()

	world.fixture.owner(name, bson.M{"isDiscoverable": true})

	require.NoError(world.t, indexsync.FeatureAuthorization(context.Background(), world.database))
	require.NoError(world.t, indexsync.Notification(context.Background(), world.database))

	rules := NewRule()
	world.recommendation.featureAuthorizationService = &FeatureAuthorization{ruleService: &rules, outboxService: &Outbox{}, host: suggestionTestHost}
	world.recommendation.notificationService = &Notification{ruleService: &rules, followingService: &Following{}, host: suggestionTestHost}

	world.actors.new = suggestionTestHost + "/@" + name
	return world.actors.new
}

// localUser loads the local account an address names
func (world *moveWorld) localUser(actorID string) model.User {

	world.t.Helper()

	userID, err := world.recommendation.userService.ParseProfileURL(world.plainSession(), actorID)
	require.NoError(world.t, err)

	user := model.NewUser()
	require.NoError(world.t, world.recommendation.userService.LoadByID(world.plainSession(), userID, &user))
	return user
}

// liveStamps counts the live consent stamps the local account gave one owner's list
func (world *moveWorld) liveStamps(ownerID primitive.ObjectID) int64 {

	world.t.Helper()

	owner := model.NewUser()
	require.NoError(world.t, world.recommendation.userService.LoadByID(world.plainSession(), ownerID, &owner))

	count, err := world.database.Collection("FeatureAuthorization").CountDocuments(context.Background(), bson.M{"collectionId": owner.ActivityPubRecommendsCollectionURL(), "deleteDate": 0})
	require.NoError(world.t, err)
	return count
}

// TestRecommendationFollowMove_LosingTheInsertRaceStillRetiresTheOldRow has another run write the new account's
// row between the check and the insert.  The unique index refuses ours, which counts as "already there": the
// winner's row is kept as it is, and the old row is still retired.
func TestRecommendationFollowMove_LosingTheInsertRaceStillRetiresTheOldRow(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	world.willConsent()
	world.listed("paper", 2, "from the old row", nil)

	raced := false

	world.recommendation.beforeMoveInsert = func() {
		raced = true
		world.fixture.member(world.owners["paper"], world.actors.new, model.FeatureStateAuthorized, bson.M{"note": "the winner's"})
	}

	_, err := world.follow()
	require.NoError(t, err, "a lost race is not a failed run")
	require.True(t, raced, "the race ran")

	require.Empty(t, world.rows(world.owners["paper"], world.actors.old), "the old row is retired")

	rows := world.rows(world.owners["paper"], world.actors.new)
	require.Len(t, rows, 1, "one live row for the new account")
	require.Equal(t, "the winner's", rows[0].Note, "the winner's row is not overwritten")
}

// TestRecommendationFollowMove_LosingTheRaceForALocalAccountKeepsTheWinnersStamp checks the stamp the loser asks
// for is the winner's own (one per list), so the loser leaves it alone.
func TestRecommendationFollowMove_LosingTheRaceForALocalAccountKeepsTheWinnersStamp(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	newActor := world.localSuccessor("successor")
	world.listed("paper", 2, "", nil)

	world.recommendation.beforeMoveInsert = func() {
		session := world.plainSession()
		successor := world.localUser(newActor)
		owner := model.NewUser()
		require.NoError(t, world.recommendation.userService.LoadByID(session, world.owners["paper"], &owner))

		row := model.NewRecommendation()
		require.NoError(t, world.recommendation.consentLocal(session, &owner, &successor, &row))
		row.UserID = owner.UserID
		row.ActorID = newActor
		require.NoError(t, world.recommendation.save(session, &row, "winner"))
	}

	_, err := world.follow()
	require.NoError(t, err)

	require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
	rows := world.rows(world.owners["paper"], newActor)
	require.Len(t, rows, 1)
	require.Equal(t, model.FeatureStateAuthorized, rows[0].FeatureState)
	require.Equal(t, int64(1), world.liveStamps(world.owners["paper"]), "the winner's stamp stays")
}

// TestRecommendation_InsertRowTakesBackAStampForARowThatWasNotSaved makes the save fail for a reason that is not a
// lost race.  The stamp granted for the row must not stay behind, because no row relies on it.
func TestRecommendation_InsertRowTakesBackAStampForARowThatWasNotSaved(t *testing.T) {

	world := newMoveWorld(t)
	newActor := world.localSuccessor("successor")
	session := world.plainSession()

	successor := world.localUser(newActor)

	owner := model.NewUser()
	require.NoError(t, world.recommendation.userService.LoadByID(session, world.owner("paper"), &owner))

	// A row that is not a valid address fails validation, which comes after the stamp was granted
	_, err := world.recommendation.insertRow(session, &owner, recommendTarget{ActorID: "not an address", LocalUser: &successor}, "", 1)
	require.Error(t, err)
	require.False(t, derp.IsConflict(err))
	require.Zero(t, world.liveStamps(owner.UserID), "the stamp went with the row that never was")
}

// failingNotifier cannot tell anyone they were recommended
type failingNotifier struct {
	recommendNotifier
}

func (failingNotifier) NotifyRecommend(data.Session, *model.User, *model.User) error {
	return derp.Internal("test", "the notification could not be written")
}

// TestRecommendationFollowMove_ALostNotificationIsSentOnTheRetry makes the notification to a local new account
// fail after its row was saved.  The run reports it and keeps the old row; the retry finds the new row, sends
// the notification, and only then retires the old one.
func TestRecommendationFollowMove_ALostNotificationIsSentOnTheRetry(t *testing.T) {

	world := newMoveWorld(t)
	world.owner("paper")
	newActor := world.localSuccessor("successor")
	world.listed("paper", 2, "", nil)

	working := world.recommendation.notificationService
	world.recommendation.notificationService = failingNotifier{recommendNotifier: working}

	notified := func() int64 {
		successor := world.localUser(newActor)
		count, err := world.database.Collection("Notification").CountDocuments(context.Background(), bson.M{"userId": successor.UserID, "deleteDate": 0})
		require.NoError(t, err)
		return count
	}

	_, err := world.follow()
	require.Error(t, err, "the failure is reported so the queue retries")
	require.Len(t, world.rows(world.owners["paper"], newActor), 1, "the new row was saved")
	require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1, "and the old one waits for the retry")
	require.Zero(t, notified())

	world.recommendation.notificationService = working

	_, err = world.follow()
	require.NoError(t, err)
	require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
	require.Len(t, world.rows(world.owners["paper"], newActor), 1)
	require.Equal(t, int64(1), notified(), "the retry sent it")

	// Doing it all again changes nothing and sends nothing more
	_, err = world.follow()
	require.NoError(t, err)
	require.Equal(t, int64(1), notified())
}

// TestRecommendationFollowMove_AMoveThatAlreadyMovedOnFollowsTheTrail has A move to B after B moved to C.  Every
// hop must be agreed by the account it names, and the rows end up on the last account.
func TestRecommendationFollowMove_AMoveThatAlreadyMovedOnFollowsTheTrail(t *testing.T) {

	run := func(world *moveWorld) error {
		session, _ := world.session()
		return world.recommendation.FollowMoveRun(session, world.actors.old, primitive.NilObjectID, recommendationMoveMaxRetries)
	}

	t.Run("FollowsToTheEnd", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 5, "kept", nil)

		third := world.actors.fed.actorID("third")
		world.actors.fed.serve("/users/new", mapof.Any{"id": world.actors.new, "type": "Person", "alsoKnownAs": []string{world.actors.old}, "movedTo": third})
		world.actors.fed.serve("/users/third", mapof.Any{"id": third, "type": "Person", "alsoKnownAs": []string{world.actors.new}})

		require.NoError(t, run(world))
		require.Empty(t, world.rows(world.owners["paper"], world.actors.old))
		require.Empty(t, world.rows(world.owners["paper"], world.actors.new))

		rows := world.rows(world.owners["paper"], third)
		require.Len(t, rows, 1)
		require.Equal(t, 5, rows[0].Rank)
		require.Equal(t, "kept", rows[0].Note)
	})

	t.Run("AHopTheNextAccountDoesNotAgreeToChangesNothing", func(t *testing.T) {
		world := newMoveWorld(t)
		world.owner("paper")
		world.listed("paper", 5, "", nil)

		third := world.actors.fed.actorID("third")
		world.actors.fed.serve("/users/new", mapof.Any{"id": world.actors.new, "type": "Person", "alsoKnownAs": []string{world.actors.old}, "movedTo": third})
		world.actors.fed.serve("/users/third", mapof.Any{"id": third, "type": "Person"}) // never claims the second account

		require.True(t, derp.IsForbidden(run(world)))
		require.Len(t, world.rows(world.owners["paper"], world.actors.old), 1)
		require.Empty(t, world.rows(world.owners["paper"], third))
	})
}

// TestVerifyMove_TrailsAreBounded checks a loop, a trail past the hop limit, and a hop that is not an address
func TestVerifyMove_TrailsAreBounded(t *testing.T) {

	t.Run("ALoopBackToTheStart", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []string{actors.old}, "movedTo": actors.old})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("ALoopBetweenTwoLaterAccounts", func(t *testing.T) {
		actors := newMoveActors(t)
		third := actors.fed.actorID("third")
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []string{actors.old}, "movedTo": third})
		actors.fed.serve("/users/third", mapof.Any{"id": third, "type": "Person", "alsoKnownAs": []string{actors.new}, "movedTo": actors.new})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
		require.Equal(t, 1, actors.fed.hitsFor("/users/new"), "an account already read is not read again")
	})

	t.Run("WithinTheLimit", func(t *testing.T) {
		actors, last := trail(t, recommendationMoveMaxHops)
		moved, err := VerifyMove(moveClient{}, actors.old)
		require.NoError(t, err)
		require.Equal(t, last, moved)
	})

	t.Run("PastTheLimit", func(t *testing.T) {
		actors, _ := trail(t, recommendationMoveMaxHops+1)
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})

	t.Run("AHopThatIsNotAnAddress", func(t *testing.T) {
		actors := newMoveActors(t)
		actors.fed.serve("/users/new", mapof.Any{"id": actors.new, "type": "Person", "alsoKnownAs": []string{actors.old}, "movedTo": "javascript:alert(1)"})
		_, err := VerifyMove(moveClient{}, actors.old)
		require.True(t, derp.IsForbidden(err), "%v", err)
	})
}

// trail serves old -> hop1 -> hop2 ... with `hops` moves in all.  Every account lists the one before it, and the
// last one stays put.  It returns the servers (with `new` set to the first hop) and the address of the last account.
func trail(t *testing.T, hops int) (moveActors, string) {

	t.Helper()

	fed := newFedServer(t)
	names := []string{"old"}

	for index := 1; index <= hops; index++ {
		names = append(names, "hop"+strconv.Itoa(index))
	}

	for index, name := range names {

		document := mapof.Any{"id": fed.actorID(name), "type": "Person"}

		if index > 0 {
			document["alsoKnownAs"] = []string{fed.actorID(names[index-1])}
		}

		if index < hops {
			document["movedTo"] = fed.actorID(names[index+1])
		}

		fed.serve("/users/"+name, document)
	}

	return moveActors{fed: fed, old: fed.actorID("old"), new: fed.actorID("hop1")}, fed.actorID(names[hops])
}

// TestRecommendationFollowMove_TheSavedCollectionFollowsAMovedMember runs a moved member through the reader.  The
// old account's posts leave the saver's feed once and the account is never read again, the new account brings
// nothing while its consent is only asked for, and its posts arrive once the answer is AUTHORIZED.
func TestRecommendationFollowMove_TheSavedCollectionFollowsAMovedMember(t *testing.T) {

	world := newMoveWorld(t)
	fed := world.actors.fed
	oldActor, newActor := world.actors.old, world.actors.new

	world.owner("paper")
	reader := world.saver("reader")
	world.save("reader", "paper")
	world.willConsent()
	world.feature("paper", oldActor)
	world.publish(fed, "old", 10, onePost("a"))
	world.publish(fed, "new", 10, onePost("n"))

	world.runAll()
	require.Len(t, world.sourcesFor(oldActor), 1)
	require.Len(t, world.newsURLs(reader), 1, "the old account's post is in the feed")

	// The old account says it moved, and the new one agrees
	world.republishActor(fed, "old", mapof.Any{"movedTo": newActor})
	world.republishActor(fed, "new", mapof.Any{"alsoKnownAs": []string{oldActor}})

	// The next read of the old account sees the move, so it is no longer carried and its profile says where it went
	world.clock = world.clock.Add(48 * time.Hour)
	world.runAll()
	require.Empty(t, world.sourcesFor(oldActor))
	require.Equal(t, newActor, world.profileDocument(oldActor)["movedTo"])

	// The task replaces the row.  The new account asks again, so nothing arrives for it yet.
	session, _ := world.session()
	require.NoError(t, world.recommendation.FollowMoveRun(session, oldActor, primitive.NilObjectID, 0))
	_, err := world.reader.savedCollectionService.ReconcileCollection(session, world.owners["paper"].Hex())
	require.NoError(t, err)

	require.Empty(t, world.newsURLs(reader), "the old account's posts are gone")
	require.Empty(t, world.sourcesFor(oldActor))
	require.Empty(t, world.sourcesFor(newActor), "not carried until it consents")

	oldHits := fed.hitsFor("/users/old/outbox")
	world.clock = world.clock.Add(48 * time.Hour)
	world.runAll()
	require.Equal(t, oldHits, fed.hitsFor("/users/old/outbox"), "a moved account is not read again")
	require.Empty(t, world.newsURLs(reader), "and the new one brought nothing while pending")
	require.Zero(t, fed.hitsFor("/users/new/outbox"), "nobody read an account that has not consented")

	// The new account answers
	_, err = world.database.Collection("Recommendation").UpdateOne(context.Background(),
		bson.M{"userId": world.owners["paper"], "actorId": newActor},
		bson.M{"$set": bson.M{"featureState": model.FeatureStateAuthorized, "featureAuthorization": "https://new.example/stamps/1"}})
	require.NoError(t, err)

	world.clock = world.clock.Add(48 * time.Hour)
	world.runAll()
	require.Len(t, world.sourcesFor(newActor), 1)
	require.Len(t, world.newsURLs(reader), 1, "the new account's post arrives")
	require.Equal(t, oldHits, fed.hitsFor("/users/old/outbox"), "the old account stays unread")
}
