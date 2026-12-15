package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests cover the hooks that take a saved Collection's stored posts back when the reason for them goes:
// each state change that stops a Collection carrying an account queues a reconcile for the Collections that
// someone saved, and only those.  Every hook has a test that fails when the hook is taken out.

// hookWorld is a reader harness with a recommendation service wired the way the hooks use it
type hookWorld struct {
	*readerHarness
	recommendation *Recommendation
}

func newHookWorld(t *testing.T) *hookWorld {

	t.Helper()

	harness := newReaderHarness(t)
	recommendation := harness.reader.savedCollectionService.recommendationService
	recommendation.savedCollectionService = harness.reader.savedCollectionService

	return &hookWorld{readerHarness: harness, recommendation: recommendation}
}

// spooled returns a session whose post-commit tasks are kept, and a function that returns the Collections the
// reconciles queued since the last call name
func (world *hookWorld) spooled() (data.Session, func() []string) {

	session, spool := world.session()

	return session, func() []string {

		names := make([]string, 0)

		for _, task := range tasksNamed(spool.Drain(), TaskSavedCollectionReconcile) {
			names = append(names, task.Arguments.GetString("collectionId"))
		}

		return names
	}
}

// TestSavedCollection_SavedAny reports which Collections someone saved, and only those
func TestSavedCollection_SavedAny(t *testing.T) {

	world := newHookWorld(t)
	saved := world.owner("saved")
	unsaved := world.owner("unsaved")
	world.saver("reader")
	world.save("reader", "saved")

	found, err := world.reader.savedCollectionService.SavedAny(world.plainSession(), []string{unsaved.Hex(), saved.Hex(), saved.Hex(), "nope", `{"$ne":""}`})
	require.NoError(t, err)
	require.Equal(t, []string{saved.Hex()}, found)

	found, err = world.reader.savedCollectionService.SavedAny(world.plainSession(), nil)
	require.NoError(t, err)
	require.Empty(t, found)
}

// TestRecommendation_ReconcileFeaturing queues one reconcile for each list that carries the account and that
// someone saved, and nothing for a list nobody saved, a list that never consented to carry it, or another account
func TestRecommendation_ReconcileFeaturing(t *testing.T) {

	world := newHookWorld(t)
	alice := "https://remote.example/users/alice"
	bob := "https://remote.example/users/bob"

	paper := world.owner("paper")
	other := world.owner("other")
	world.owner("empty")
	world.owner("pending")

	world.feature("paper", alice)
	world.feature("paper", bob)
	world.feature("other", alice)
	world.feature("empty", alice)
	world.fixture.member(world.owners["pending"], alice, model.FeatureStatePending, nil)

	world.saver("reader")
	world.save("reader", "paper")
	world.save("reader", "other")
	world.save("reader", "pending")

	session, queued := world.spooled()

	world.recommendation.ReconcileFeaturing(session, alice)
	require.ElementsMatch(t, []string{paper.Hex(), other.Hex()}, queued(), "paper and other carry alice and were saved")

	world.recommendation.ReconcileFeaturing(session, bob)
	require.Equal(t, []string{paper.Hex()}, queued())

	world.recommendation.ReconcileFeaturing(session, "https://remote.example/users/nobody")
	world.recommendation.ReconcileFeaturing(session, "")
	require.Empty(t, queued())

}

// TestRecommendation_ReconcileOwnerIfSaved queues for a saved Collection and for nothing else
func TestRecommendation_ReconcileOwnerIfSaved(t *testing.T) {

	world := newHookWorld(t)
	paper := world.owner("paper")
	world.owner("empty")
	world.saver("reader")
	world.save("reader", "paper")

	session, queued := world.spooled()

	world.recommendation.ReconcileOwnerIfSaved(session, paper)
	require.Equal(t, []string{paper.Hex()}, queued())

	world.recommendation.ReconcileOwnerIfSaved(session, world.owners["empty"])
	world.recommendation.ReconcileOwnerIfSaved(session, primitive.NewObjectID())
	require.Empty(t, queued())
}

// TestUser_ReconcileSavedCollections covers the User side of the hook: an owner who stops publishing, and a
// member who stops being carried, each queue a reconcile for the Collections someone saved; a User who is still
// fine, or who is on no list, queues nothing
func TestUser_ReconcileSavedCollections(t *testing.T) {

	world := newHookWorld(t)
	service := &User{recommendationService: world.recommendation}

	paper := world.owner("paper")
	world.saver("reader")
	world.save("reader", "paper")

	// A local publication that paper carries, and that another list does too (which nobody saved)
	columnistID := world.owner("columnist")
	world.owner("quiet")
	columnist := model.NewUser()
	columnist.UserID = columnistID
	columnist.ProfileURL = "https://local.example/@columnist"
	columnist.AccountType = model.AccountTypeWriter
	columnist.IsPublic = true
	columnist.IsIndexable = true

	world.fixture.member(paper, columnist.ProfileURL, model.FeatureStateAuthorized, nil)
	world.fixture.member(world.owners["quiet"], columnist.ProfileURL, model.FeatureStateAuthorized, nil)

	session, queued := world.spooled()

	// Nothing about the User changed what a Collection may carry
	service.reconcileSavedCollections(session, &columnist)
	require.Empty(t, queued())

	member := func(change func(user *model.User)) []string {
		user := columnist
		change(&user)
		service.reconcileSavedCollections(session, &user)
		return queued()
	}

	require.Equal(t, []string{paper.Hex()}, member(func(user *model.User) { user.NoRecommend = true }), "opted out of being recommended")
	require.Equal(t, []string{paper.Hex()}, member(func(user *model.User) { user.IsPublic = false }), "went private")
	require.Equal(t, []string{paper.Hex()}, member(func(user *model.User) { user.IsIndexable = false }), "turned search indexing off")
	require.Equal(t, []string{paper.Hex()}, member(func(user *model.User) { user.AccountType = model.AccountTypeStandard }), "no longer a publication")
	require.Equal(t, []string{paper.Hex()}, member(func(user *model.User) { user.MovedTo = "https://elsewhere.example/@columnist" }), "moved")

	// The owner's side: paper stops publishing
	owner := model.NewUser()
	owner.UserID = paper
	owner.ProfileURL = "https://local.example/@paper"
	owner.AccountType = model.AccountTypeWriter
	owner.IsPublic = true

	service.reconcileSavedCollections(session, &owner)
	require.Empty(t, queued(), "still publishing")

	owner.IsPublic = false
	service.reconcileSavedCollections(session, &owner)
	require.Equal(t, []string{paper.Hex()}, queued(), "went private")

	owner.IsPublic = true
	owner.MovedTo = "https://elsewhere.example/@paper"
	service.reconcileSavedCollections(session, &owner)
	require.Equal(t, []string{paper.Hex()}, queued(), "moved")

	owner.MovedTo = ""
	owner.AccountType = model.AccountTypeStandard
	service.reconcileSavedCollections(session, &owner)
	require.Equal(t, []string{paper.Hex()}, queued(), "no longer a publication")

	// A User who is on no list and owns no saved Collection queues nothing, however they changed
	stranger := model.NewUser()
	stranger.UserID = primitive.NewObjectID()
	stranger.ProfileURL = "https://local.example/@stranger"
	stranger.NoRecommend = true
	service.reconcileSavedCollections(session, &stranger)
	require.Empty(t, queued())

	// Without a recommendation service (a bare test wiring) the hook does nothing and does not panic
	(&User{}).reconcileSavedCollections(session, &owner)
	require.Empty(t, queued())
}

// TestUser_ReconcileSavedCollections_TakesPostsBack runs a queued reconcile after an owner goes private, and shows
// that the saver's posts of that Collection are gone and another saver's Collection is untouched
func TestUser_ReconcileSavedCollections_TakesPostsBack(t *testing.T) {

	world := newLifecycle(t)
	recommendation := world.reader.savedCollectionService.recommendationService
	recommendation.savedCollectionService = world.service()
	service := &User{recommendationService: recommendation}

	session, spool := world.session()
	owner := model.NewUser()
	owner.UserID = world.owners["paper"]
	owner.ProfileURL = "https://local.example/@paper"
	owner.AccountType = model.AccountTypeWriter
	owner.IsPublic = false

	_, err := world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": owner.UserID}, bson.M{"$set": bson.M{"isPublic": false}})
	require.NoError(t, err)

	service.reconcileSavedCollections(session, &owner)

	tasks := tasksNamed(spool.Drain(), TaskSavedCollectionReconcile)
	require.Len(t, tasks, 1)

	_, err = world.service().ReconcileCollection(world.plainSession(), tasks[0].Arguments.GetString("collectionId"))
	require.NoError(t, err)

	require.Empty(t, world.urls("s2"))
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s1"), "other still brings alice's posts")
	require.Len(t, world.urls("s4"), 2)
}

// TestUser_Save_ReconcilesSavedCollections runs the real Save: a save that takes a publication private queues a
// reconcile for its saved Collection, and a save that opts a listed member out queues one for each saved list that
// carries it.  A save that changes neither queues nothing.  This is what fails if Save stops calling the hook.
func TestUser_Save_ReconcilesSavedCollections(t *testing.T) {

	world := newHookWorld(t)
	changes := bson.M{"emailAddress": "writer@local.example", "createDate": 1, "isDiscoverable": true, "isIndexable": true}

	paper := world.fixture.owner("paper", changes)
	world.owners["paper"] = paper
	columnistID := world.fixture.owner("columnist", changes)
	world.saver("reader")
	world.save("reader", "paper")
	// Save gives every User the profile address host + "/@" + id
	world.fixture.member(paper, suggestionTestHost+"/@"+columnistID.Hex(), model.FeatureStateAuthorized, nil)

	// Neither webhooks nor attributions are delivered here.  Each webhook send runs in its own goroutine, so the
	// test waits for them, and nothing is left running when it ends.
	sent := make(chan struct{}, 10)
	refuse := func(time.Duration) (data.Session, context.CancelFunc, error) {
		return nil, nil, derp.Internal("test", "Not delivered in this test")
	}

	webhooks := &Webhook{newSession: func(timeout time.Duration) (data.Session, context.CancelFunc, error) {
		sent <- struct{}{}
		return refuse(timeout)
	}}

	userService := &User{
		domainService:         &Domain{},
		keyService:            &EncryptionKey{},
		outbox2Service:        &Outbox2{},
		recommendationService: world.recommendation,
		streamService:         &Stream{newSession: refuse},
		templateService:       &Template{},
		webhookService:        webhooks,
		sseUpdateChannel:      make(chan realtime.Message, 10),
		host:                  suggestionTestHost,
	}

	session, queued := world.spooled()

	load := func(userID primitive.ObjectID) model.User {
		user := model.NewUser()
		require.NoError(t, userService.Load(session, exp.Equal("_id", userID), &user))
		return user
	}

	// A save that changes nothing queues nothing
	owner := load(paper)
	require.NoError(t, userService.Save(session, &owner, "test"))
	require.Empty(t, queued())

	// The owner goes private
	owner.IsPublic = false
	require.NoError(t, userService.Save(session, &owner, "test"))
	require.Equal(t, []string{paper.Hex()}, queued())

	// A member who is listed opts out of being recommended
	columnist := load(columnistID)
	require.NoError(t, userService.Save(session, &columnist, "test"))
	require.Empty(t, queued(), "still eligible")

	columnist.NoRecommend = true
	require.NoError(t, userService.Save(session, &columnist, "test"))
	require.Equal(t, []string{paper.Hex()}, queued())

	for range 4 {
		select {
		case <-sent:
		case <-time.After(5 * time.Second):
			t.Fatal("a Save never sent its webhook")
		}
	}
}

// remoteProfileWithHooks returns a RemoteProfile service whose profile writes reach the recommendation hooks
func (world *hookWorld) remoteProfile() *RemoteProfile {
	return &RemoteProfile{recommendation: world.recommendation, hostname: "local.example.com"}
}

// TestRemoteProfile_MarkUnavailable_TakesPostsBack has an account's server answer 410: the profile is marked, a
// reconcile is queued for each saved list that carried it, and running it removes the account's stored posts
func TestRemoteProfile_MarkUnavailable_TakesPostsBack(t *testing.T) {

	world := newLifecycle(t)
	hooks := &hookWorld{readerHarness: world.readerHarness, recommendation: world.reader.savedCollectionService.recommendationService}
	hooks.recommendation.savedCollectionService = world.service()
	profiles := hooks.remoteProfile()

	// The fixture profile stores nothing about the read, so it is a profile that was read at some point
	_, err := world.database.Collection("RemoteProfile").UpdateOne(context.Background(), bson.M{"actorId": world.bob}, bson.M{"$set": bson.M{"fetchedDate": 1}})
	require.NoError(t, err)

	session, spool := world.session()
	require.NoError(t, profiles.MarkUnavailable(session, world.bob, 410))

	tasks := tasksNamed(spool.Drain(), TaskSavedCollectionReconcile)
	require.Len(t, tasks, 1, "only paper carries bob")
	require.Equal(t, world.owners["paper"].Hex(), tasks[0].Arguments.GetString("collectionId"))

	removed, err := world.service().ReconcileCollection(world.plainSession(), tasks[0].Arguments.GetString("collectionId"))
	require.NoError(t, err)
	require.Equal(t, int64(9), removed, "bob's three posts, for each of paper's three savers")
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s2"))
}

// TestRemoteProfile_RefreshFromActor_QueuesOnlyOnARefusal has the account publish a refusal, which queues a
// reconcile, and then an actor that still consents, which queues none
func TestRemoteProfile_RefreshFromActor_QueuesOnlyOnARefusal(t *testing.T) {

	world := newHookWorld(t)
	actorID := "https://remote.example/users/alice"
	paper := world.owner("paper")
	world.feature("paper", actorID)
	world.saver("reader")
	world.save("reader", "paper")

	profiles := world.remoteProfile()
	session, spool := world.session()

	actor := func(changes mapof.Any) streams.Document {

		document := mapof.Any{"id": actorID, "type": "Person", "preferredUsername": "alice", "name": "Alice"}

		for key, value := range changes {
			document[key] = value
		}

		return streams.NewDocument(document)
	}

	_, err := profiles.RefreshFromActor(session, actor(mapof.Any{}), nil)
	require.NoError(t, err)
	require.Empty(t, tasksNamed(spool.Drain(), TaskSavedCollectionReconcile), "an account that consents is still carried")

	_, err = profiles.RefreshFromActor(session, actor(mapof.Any{"discoverable": false}), nil)
	require.NoError(t, err)

	tasks := tasksNamed(spool.Drain(), TaskSavedCollectionReconcile)
	require.Len(t, tasks, 1)
	require.Equal(t, paper.Hex(), tasks[0].Arguments.GetString("collectionId"))
}

// TestSavedCollection_RemoveBlockedSavers removes an owner's Collection posts from the feeds of the Users the
// owner blocked, and from nobody else's: not a saver the rule does not name, not the blocked User's feed from
// another Collection, and not anyone's feed when the key matches nobody
func TestSavedCollection_RemoveBlockedSavers(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	// The rule's key is the blocked User's own actor key, which is what Rule-Cleanup carries
	s1Key := model.ActorMatchKeys("https://local.example/@s1")[0]
	removed, err := world.service().RemoveBlockedSavers(session, world.owners["paper"], "ACTOR:https://nobody.example/@nobody")
	require.NoError(t, err)
	require.Zero(t, removed)
	require.Equal(t, world.all(), world.urls("s2"), "a key that names no saver removes nothing")

	removed, err = world.service().RemoveBlockedSavers(session, world.owners["paper"], s1Key)
	require.NoError(t, err)
	require.Equal(t, int64(3), removed, "bob's three posts, which only paper brought to s1")

	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s1"), "other still brings alice's posts")
	require.Equal(t, []string{"other"}, world.collectionsOf("s1", world.post("alice", "a")))

	for _, saver := range []string{"s2", "s3"} {
		require.Equal(t, world.all(), world.urls(saver), saver)
	}

	require.Len(t, world.urls("s4"), 2)

	// The saves stay, as they do for every other block
	rows, err := world.database.Collection("SavedCollection").CountDocuments(context.Background(), bson.M{"collectionId": world.owners["paper"].Hex()})
	require.NoError(t, err)
	require.Equal(t, int64(3), rows)

	// Repeating it, or an owner nobody saved, or no key, changes nothing
	removed, err = world.service().RemoveBlockedSavers(session, world.owners["paper"], s1Key)
	require.NoError(t, err)
	require.Zero(t, removed)

	removed, err = world.service().RemoveBlockedSavers(session, primitive.NewObjectID(), s1Key)
	require.NoError(t, err)
	require.Zero(t, removed)

	removed, err = world.service().RemoveBlockedSavers(session, world.owners["paper"], "")
	require.NoError(t, err)
	require.Zero(t, removed)
	require.Equal(t, world.all(), world.urls("s3"))

	// A DOMAIN rule names every saver on that domain, and only the owner's Collection loses its posts
	removed, err = world.service().RemoveBlockedSavers(session, world.owners["paper"], model.ActorMatchKeys("https://local.example/@s1")[1])
	require.NoError(t, err)
	require.Equal(t, int64(10), removed, "s2 and s3 lose five posts each")
	require.Empty(t, world.urls("s2"))
	require.Len(t, world.urls("s4"), 2)
}

// TestCollectionReader_SwitchOffStillTakesPostsBack turns the reader off after it stored posts, then has an account
// withdraw: the Index task still removes the posts, and still reads nothing and queues nothing
func TestCollectionReader_SwitchOffStillTakesPostsBack(t *testing.T) {

	world := newLifecycle(t)
	world.setFeature("paper", world.bob, model.FeatureStateRefused)
	world.settings.Enabled = false
	world.clock = world.clock.Add(time.Hour)

	hitsBefore := world.fed.total()
	rowsBefore := world.rowCount()

	session, spool := world.session()
	cycle, err := world.reader.Index(session)
	require.NoError(t, err)

	require.Equal(t, 9, cycle.Reconciled, "bob's three posts, for each of paper's three savers")
	require.Zero(t, cycle.Members)
	require.Zero(t, cycle.Queued)
	require.Empty(t, spool.Drain(), "nothing is queued with the switch off")
	require.Equal(t, rowsBefore, world.rowCount(), "no row is made or removed")
	require.Equal(t, hitsBefore, world.fed.total(), "nothing is asked of any server")
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s2"))

	// The next cycle has nothing left to remove
	session, _ = world.session()
	cycle, err = world.reader.Index(session)
	require.NoError(t, err)
	require.Zero(t, cycle.Reconciled)
}

// TestRecommendedActors_MovedAndGoneAreIneligible pins the two eligibility rules the hooks rely on: a moved local
// member, and a remote member that is gone or moved, are no longer carried
func TestRecommendedActors_MovedAndGoneAreIneligible(t *testing.T) {

	writer := model.NewUser()
	writer.AccountType = model.AccountTypeWriter
	writer.IsPublic = true
	require.False(t, localRecommendedActor(&writer).IsIneligible)

	writer.MovedTo = "https://elsewhere.example/@writer"
	require.True(t, localRecommendedActor(&writer).IsIneligible)

	profile := model.NewRemoteProfile()
	profile.FetchedDate = 1
	require.False(t, remoteRecommendedActor(&profile).IsIneligible)

	// A refusal that may pass does not take a member off the list: 401, 403, or fewer than three 404s in a row
	profile.IsUnavailable = true

	for _, code := range []int{0, 401, 403, 500} {
		profile.UnavailableCode = code
		profile.UnavailableCount = 99
		require.False(t, remoteRecommendedActor(&profile).IsIneligible, "code %d", code)
	}

	profile.UnavailableCode = 404
	profile.UnavailableCount = model.RemoteProfileGoneAfter - 1
	require.False(t, remoteRecommendedActor(&profile).IsIneligible, "one 404 is not gone")

	profile.UnavailableCount = model.RemoteProfileGoneAfter
	require.True(t, remoteRecommendedActor(&profile).IsIneligible, "a run of 404s is")

	profile.UnavailableCode = 410
	profile.UnavailableCount = 1
	require.True(t, remoteRecommendedActor(&profile).IsIneligible, "one 410 is")

	profile.IsUnavailable = false
	profile.MovedTo = "https://elsewhere.example/users/writer"
	require.True(t, remoteRecommendedActor(&profile).IsIneligible)
}

// TestUser_ReconcileSavedCollections_OwnerMoves covers a publication that moves away while others have its
// Collection saved.  Emissary does not hand the Collection to the new account (the Collection is named by this
// User's id, and a new account cannot be verified or asked), so the Collection carries nobody.  The savers keep
// their saves, so they can still unsave, their feeds lose what the Collection brought exactly once, and the
// member-move task is never queued, because the owner is not on anyone's list.
func TestUser_ReconcileSavedCollections_OwnerMoves(t *testing.T) {

	world := newLifecycle(t)
	recommendation := world.reader.savedCollectionService.recommendationService
	collections := world.service()
	recommendation.savedCollectionService = collections
	service := &User{recommendationService: recommendation}

	paper := world.owners["paper"]
	paperID := paper.Hex()

	members, err := collections.currentMembers(world.plainSession(), paper)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{world.alice, world.bob}, members)

	saves := func() int {
		count, err := world.database.Collection("SavedCollection").CountDocuments(context.Background(), bson.M{"collectionId": paperID})
		require.NoError(t, err)
		return int(count)
	}

	require.Equal(t, 3, saves())

	// The owner's account moves
	movedTo := "https://elsewhere.example/@paper"
	_, err = world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": paper}, bson.M{"$set": bson.M{"movedTo": movedTo}})
	require.NoError(t, err)

	owner := model.NewUser()
	owner.UserID = paper
	owner.ProfileURL = "https://local.example/@paper"
	owner.AccountType = model.AccountTypeWriter
	owner.IsPublic = true
	owner.MovedTo = movedTo

	session, spool := world.session()
	service.reconcileSavedCollections(session, &owner)

	queued := spool.Drain()
	require.Len(t, tasksNamed(queued, TaskSavedCollectionReconcile), 1)
	require.Empty(t, tasksNamed(queued, TaskRecommendationFollowMove), "an owner is not a listed member, so there is nobody to replace")

	// The Collection carries nobody, under the new account's id as well as the old
	members, err = collections.currentMembers(world.plainSession(), paper)
	require.NoError(t, err)
	require.Empty(t, members)

	// The first reconcile takes the posts back, the second finds nothing left to do
	removed, err := collections.ReconcileCollection(world.plainSession(), paperID)
	require.NoError(t, err)
	require.NotZero(t, removed)

	require.Empty(t, world.urls("s2"))
	require.Empty(t, world.urls("s3"))
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s1"), "the other Collection still brings alice's posts")
	require.Len(t, world.urls("s4"), 2, "a saver of another Collection is untouched")

	removed, err = collections.ReconcileCollection(world.plainSession(), paperID)
	require.NoError(t, err)
	require.Zero(t, removed, "a second run is a no-op")

	// The saves stay, so a saver can still unsave, and nothing was made for the new account
	require.Equal(t, 3, saves())
	require.NoError(t, collections.Unsave(world.plainSession(), world.savers["s3"], paperID))
	require.Equal(t, 2, saves(), "a saver can still unsave")

	count, err := world.database.Collection("SavedCollection").CountDocuments(context.Background(), bson.M{"collectionId": movedTo})
	require.NoError(t, err)
	require.Zero(t, count)

	// The member-move task leaves the list alone: nothing is queued, and the owner's rows are as they were
	recommendation.QueueFollowMove(session, owner.ProfileURL)
	require.Empty(t, tasksNamed(spool.Drain(), TaskRecommendationFollowMove))

	rows, err := recommendation.Query(world.plainSession(), exp.Equal("userId", paper))
	require.NoError(t, err)
	require.Len(t, rows, 2)

	// If the move is undone, the Collection carries its members again.  Nothing was deleted that would have to
	// be rebuilt, and the saves are still there for the reader's next due read to serve.
	_, err = world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": paper}, bson.M{"$unset": bson.M{"movedTo": ""}})
	require.NoError(t, err)

	members, err = collections.currentMembers(world.plainSession(), paper)
	require.NoError(t, err)
	require.ElementsMatch(t, []string{world.alice, world.bob}, members)
}
