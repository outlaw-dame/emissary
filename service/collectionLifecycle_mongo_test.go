package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests cover what happens to the posts a saved Collection brought once the reason for them goes away:
// the User unsaves, an account leaves or withdraws, the owner goes, or the posts get old.  Every scenario has at
// least two Users who saved the same Collection, because the rule that matters most is that one User's cleanup
// never touches another's feed.

// lifecycle is a reader harness with two publications and two remote accounts on one fake server
type lifecycle struct {
	*readerHarness
	fed   *fedServer
	alice string
	bob   string
}

// newLifecycle sets up this world: "paper" features alice and bob, "other" features alice only.  Three Users
// saved paper (s1, s2, s3); s1 and s4 saved other.  Alice posted a and b, bob posted c, d and e.  One cycle has run,
// so every post is in every saver's feed.
func newLifecycle(t *testing.T) *lifecycle {

	t.Helper()

	harness := newReaderHarness(t)
	fed := newFedServer(t)
	world := &lifecycle{readerHarness: harness, fed: fed, alice: fed.actorID("alice"), bob: fed.actorID("bob")}

	harness.owner("paper")
	harness.owner("other")
	harness.feature("paper", world.alice)
	harness.feature("paper", world.bob)
	harness.feature("other", world.alice)

	for _, name := range []string{"s1", "s2", "s3", "s4"} {
		harness.saver(name)
	}

	harness.save("s1", "paper")
	harness.save("s2", "paper")
	harness.save("s3", "paper")
	harness.save("s1", "other")
	harness.save("s4", "other")

	harness.publish(fed, "alice", 10, onePost("a"), onePost("b"))
	harness.publish(fed, "bob", 10, onePost("c"), onePost("d"), onePost("e"))

	_, reads := harness.runAll()
	require.Len(t, reads, 2)

	return world
}

// post returns the URL of one of the account's posts
func (world *lifecycle) post(account string, name string) string {
	return world.fed.actorID(account) + "/posts/" + name
}

// items returns a User's live NewsItems by URL
func (world *lifecycle) items(saver string) map[string]model.NewsItem {

	result := make(map[string]model.NewsItem)

	for _, item := range world.newsItems(world.savers[saver]) {
		result[item.URL] = item
	}

	return result
}

// urls returns the sorted URLs of a User's live posts
func (world *lifecycle) urls(saver string) []string {
	return world.newsURLs(world.savers[saver])
}

// collectionsOf returns the Collections that brought one post to one User, as publication names
func (world *lifecycle) collectionsOf(saver string, url string) []string {

	item, found := world.items(saver)[url]
	require.True(world.t, found, "%s has %s", saver, url)

	result := make([]string, 0)

	for name, ownerID := range world.owners {
		if item.CollectionIDs.Contains(ownerID.Hex()) {
			result = append(result, name)
		}
	}

	return result
}

// all returns every post, sorted, which is what a saver of everything holds
func (world *lifecycle) all() []string {
	return []string{world.post("alice", "a"), world.post("alice", "b"), world.post("bob", "c"), world.post("bob", "d"), world.post("bob", "e")}
}

// service returns the SavedCollection service the reader uses
func (world *lifecycle) service() *SavedCollection {
	return world.reader.savedCollectionService
}

// update changes the live NewsItems of one User that match a filter
func (world *lifecycle) update(saver string, filter bson.M, change bson.M) {

	world.t.Helper()

	filter["userId"] = world.savers[saver]
	_, err := world.database.Collection("NewsFeed").UpdateMany(context.Background(), filter, change)
	require.NoError(world.t, err)
}

// setFeature changes the consent of one account on one publication's list
func (world *lifecycle) setFeature(owner string, actorID string, state string) {

	world.t.Helper()

	_, err := world.database.Collection("Recommendation").UpdateOne(context.Background(),
		bson.M{"userId": world.owners[owner], "actorId": actorID}, bson.M{"$set": bson.M{"featureState": state}})
	require.NoError(world.t, err)
}

// TestCollectionLifecycle_StartsWithEverythingInEveryFeed pins the starting point the other tests change
func TestCollectionLifecycle_StartsWithEverythingInEveryFeed(t *testing.T) {

	world := newLifecycle(t)

	for _, saver := range []string{"s1", "s2", "s3"} {
		require.Equal(t, world.all(), world.urls(saver), saver)
	}

	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s4"), "s4 saved other, which features alice only")
	require.ElementsMatch(t, []string{"paper", "other"}, world.collectionsOf("s1", world.post("alice", "a")))
	require.ElementsMatch(t, []string{"paper"}, world.collectionsOf("s1", world.post("bob", "c")))
}

// TestCollectionLifecycle_UnsaveRemovesOnlyThatCollectionsPosts unsaves paper for s1.  What only paper brought is
// deleted; what something else also brought, or the User answered, stays; and no other User's feed changes.
func TestCollectionLifecycle_UnsaveRemovesOnlyThatCollectionsPosts(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	// s1 liked c, and a followed hashtag also brought d
	world.update("s1", bson.M{"url": world.post("bob", "c")}, bson.M{"$set": bson.M{"response": bson.M{"like": primitive.NewObjectID()}}})
	world.update("s1", bson.M{"url": world.post("bob", "d")}, bson.M{"$set": bson.M{"matchedTags": bson.A{"apple"}}})

	before := map[string][]string{}

	for _, saver := range []string{"s2", "s3", "s4"} {
		before[saver] = world.urls(saver)
	}

	require.NoError(t, world.service().Unsave(session, world.savers["s1"], world.owners["paper"].Hex()))

	// Gone: bob's e, which only paper brought
	require.NotContains(t, world.urls("s1"), world.post("bob", "e"))

	// Kept: alice's posts (other still brings them), c (answered) and d (a tag brought it too)
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b"), world.post("bob", "c"), world.post("bob", "d")}, world.urls("s1"))
	require.Equal(t, []string{"other"}, world.collectionsOf("s1", world.post("alice", "a")), "only the unsaved Collection is taken off")
	require.Empty(t, world.collectionsOf("s1", world.post("bob", "c")))
	require.Empty(t, world.collectionsOf("s1", world.post("bob", "d")))
	require.Equal(t, []string{"apple"}, []string(world.items("s1")[world.post("bob", "d")].MatchedTags))

	// Nobody else's feed moved, not even a User who saved the same Collection
	for saver, urls := range before {
		require.Equal(t, urls, world.urls(saver), saver)
	}

	require.ElementsMatch(t, []string{"paper"}, world.collectionsOf("s2", world.post("alice", "a")))

	// Unsaving again, or unsaving something never saved, is not an error and changes nothing
	require.NoError(t, world.service().Unsave(session, world.savers["s1"], world.owners["paper"].Hex()))
	require.NoError(t, world.service().Unsave(session, world.savers["s4"], world.owners["paper"].Hex()))
	require.Equal(t, before["s4"], world.urls("s4"))
	require.Len(t, world.urls("s1"), 4)
}

// TestCollectionLifecycle_RemoveCollectionRefusesNoUsers is the guard against an empty scope turning into
// everyone's feeds
func TestCollectionLifecycle_RemoveCollectionRefusesNoUsers(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	removed, err := queries.NewsFeedRemoveCollection(session.Context(), session.Collection("NewsFeed"), nil, world.owners["paper"].Hex(), nil, 1)
	require.NoError(t, err)
	require.Zero(t, removed)

	removed, err = queries.NewsFeedRemoveCollection(session.Context(), session.Collection("NewsFeed"), []primitive.ObjectID{world.savers["s1"]}, "", nil, 1)
	require.NoError(t, err)
	require.Zero(t, removed)

	require.Equal(t, world.all(), world.urls("s2"))
}

// TestCollectionLifecycle_ReconcileRemovesAWithdrawnMember has bob withdraw consent from paper.  His posts leave
// the feeds of paper's savers, alice's stay, and a second run finds nothing to do.
func TestCollectionLifecycle_ReconcileRemovesAWithdrawnMember(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	// Nothing has changed yet, so nothing is removed
	removed, err := world.service().ReconcileCollection(session, world.owners["paper"].Hex())
	require.NoError(t, err)
	require.Zero(t, removed)

	world.setFeature("paper", world.bob, model.FeatureStateRefused)

	removed, err = world.service().ReconcileCollection(session, world.owners["paper"].Hex())
	require.NoError(t, err)
	require.Equal(t, int64(9), removed, "bob's three posts, for each of paper's three savers")

	for _, saver := range []string{"s1", "s2", "s3"} {
		require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls(saver), saver)
	}

	// s1 also saved other, which never featured bob, and s4 saved only other
	require.Len(t, world.urls("s4"), 2)

	// Alice's posts still name paper
	require.ElementsMatch(t, []string{"paper", "other"}, world.collectionsOf("s1", world.post("alice", "a")))

	// Reconciling again changes nothing
	removed, err = world.service().ReconcileCollection(session, world.owners["paper"].Hex())
	require.NoError(t, err)
	require.Zero(t, removed)
	require.Len(t, world.urls("s2"), 2)
}

// TestCollectionLifecycle_ReconcileKeepsPostsAnotherCollectionBrought has alice withdraw from paper only: the
// posts s1 holds through other stay, the posts only paper brought go, and s4's feed is not touched
func TestCollectionLifecycle_ReconcileKeepsPostsAnotherCollectionBrought(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	world.setFeature("paper", world.alice, model.FeatureStateRefused)

	_, err := world.service().ReconcileCollection(session, world.owners["paper"].Hex())
	require.NoError(t, err)

	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b"), world.post("bob", "c"), world.post("bob", "d"), world.post("bob", "e")}, world.urls("s1"),
		"s1 keeps alice's posts, because other also brings them")
	require.Equal(t, []string{"other"}, world.collectionsOf("s1", world.post("alice", "a")))

	require.Equal(t, []string{world.post("bob", "c"), world.post("bob", "d"), world.post("bob", "e")}, world.urls("s2"), "s2 saved only paper")
	require.Len(t, world.urls("s4"), 2)
}

// TestCollectionLifecycle_ReconcileHandlesAnOwnerWhoWentPrivate removes everything the owner's Collection
// brought once the owner stops publishing, and leaves other Collections alone
func TestCollectionLifecycle_ReconcileHandlesAnOwnerWhoWentPrivate(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	_, err := world.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": world.owners["paper"]}, bson.M{"$set": bson.M{"isPublic": false}})
	require.NoError(t, err)

	_, err = world.service().ReconcileCollection(session, world.owners["paper"].Hex())
	require.NoError(t, err)

	require.Empty(t, world.urls("s2"))
	require.Empty(t, world.urls("s3"))
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s1"), "other still brings alice's posts")
	require.Equal(t, []string{"other"}, world.collectionsOf("s1", world.post("alice", "a")))
	require.Len(t, world.urls("s4"), 2)
}

// TestCollectionLifecycle_ReconcileRejectsAnInvalidCollection never lets a request-shaped value near the database
func TestCollectionLifecycle_ReconcileRejectsAnInvalidCollection(t *testing.T) {

	world := newLifecycle(t)

	for _, id := range []string{"", "nope", `{"$ne":""}`, world.owners["paper"].Hex() + "0"} {
		_, err := world.service().ReconcileCollection(world.plainSession(), id)
		require.Error(t, err, id)
	}

	require.Equal(t, world.all(), world.urls("s1"))
}

// TestCollectionLifecycle_OwnerDeletedRemovesTheirCollectionsPosts deletes paper's saves, as deleting its owner
// does, and checks that every saver loses what paper brought and nothing else
func TestCollectionLifecycle_OwnerDeletedRemovesTheirCollectionsPosts(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	require.NoError(t, world.service().DeleteByCollectionID(session, world.owners["paper"].Hex()))

	require.Empty(t, world.urls("s2"))
	require.Empty(t, world.urls("s3"))
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s1"))
	require.Equal(t, []string{"other"}, world.collectionsOf("s1", world.post("alice", "a")))
	require.Len(t, world.urls("s4"), 2)

	count, err := session.Collection("SavedCollection").Count(exp.Equal("collectionId", world.owners["paper"].Hex()))
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestCollectionLifecycle_IndexHealsMissedChanges has an account leave without anyone running the reconcile task,
// and checks that the next Index cycle repairs the feeds, and that a second cycle has nothing to repair
func TestCollectionLifecycle_IndexHealsMissedChanges(t *testing.T) {

	world := newLifecycle(t)

	world.setFeature("paper", world.bob, model.FeatureStateRefused)
	world.clock = world.clock.Add(time.Hour)

	cycle, _ := world.cycle()
	require.Equal(t, 9, cycle.Reconciled)
	require.Equal(t, []string{world.post("alice", "a"), world.post("alice", "b")}, world.urls("s2"))

	cycle, _ = world.cycle()
	require.Zero(t, cycle.Reconciled)
}

// TestCollectionLifecycle_ReconcileRotates checks that a pass checks no more than the per-cycle share, and that
// the cycles take turns so every Collection is reached
func TestCollectionLifecycle_ReconcileRotates(t *testing.T) {

	world := newLifecycle(t)
	session := world.plainSession()

	states, err := world.service().savedStates(session)
	require.NoError(t, err)
	require.Len(t, states, 2)

	world.setFeature("paper", world.bob, model.FeatureStateRefused)

	// With fewer Collections than the share, every cycle checks them all, wherever it starts
	states, err = world.service().savedStates(session)
	require.NoError(t, err)

	require.Equal(t, int64(9), world.service().reconcileStates(session, states, 12345))
	require.Zero(t, world.service().reconcileStates(session, states, 12346))
}

/******************************************
 * Rows nobody wants
 ******************************************/

// TestCollectionLifecycle_IdleRowsAreDeletedAfterTheGrace deletes the rows of accounts nobody features, but only
// once they have been unused past the grace period, and never one a server holds or one still wanted
func TestCollectionLifecycle_IdleRowsAreDeletedAfterTheGrace(t *testing.T) {

	world := newLifecycle(t)
	now := world.clock.Unix()
	old := now - int64(collectionReaderIdleGrace/time.Second) - 3600

	insert := func(actorID string, changes bson.M) {

		row := bson.M{"_id": primitive.NewObjectID(), "actorId": actorID, "status": "OK", "nextFetch": now + 100000, "failures": 0, "createDate": old}

		for key, value := range changes {
			row[key] = value
		}

		_, err := world.database.Collection("CollectionMember").InsertOne(context.Background(), row)
		require.NoError(t, err)
	}

	insert("https://idle.example/users/old", nil)
	insert("https://idle.example/users/fresh", bson.M{"createDate": now - 3600})
	insert("https://idle.example/users/read-lately", bson.M{"lastFetched": now - 3600})
	insert("https://idle.example/users/held", bson.M{"leaseUntil": now + 600})
	insert("https://idle.example/users/read-long-ago", bson.M{"lastFetched": old})

	before := world.rowCount()
	require.Equal(t, int64(7), before, "alice and bob, and five more")

	cycle, _ := world.cycle()
	require.Equal(t, 2, cycle.Idle)
	require.Equal(t, int64(5), world.rowCount())

	for _, kept := range []string{"fresh", "read-lately", "held"} {
		require.Equal(t, "https://idle.example/users/"+kept, world.row("https://idle.example/users/"+kept).ActorID)
	}

	// The accounts a Collection still features keep their rows, however old
	require.Equal(t, world.alice, world.row(world.alice).ActorID)
	require.Equal(t, world.bob, world.row(world.bob).ActorID)

	// And a second cycle has nothing more to delete
	cycle, _ = world.cycle()
	require.Zero(t, cycle.Idle)
}

// TestCollectionLifecycle_AnOldRowThatIsWantedIsKept makes the demand test explicit: a very old row for an
// account that is featured survives
func TestCollectionLifecycle_AnOldRowThatIsWantedIsKept(t *testing.T) {

	world := newLifecycle(t)
	old := world.clock.Unix() - 100*24*3600

	_, err := world.database.Collection("CollectionMember").UpdateMany(context.Background(), bson.M{}, bson.M{"$set": bson.M{"createDate": old}, "$unset": bson.M{"lastFetched": ""}})
	require.NoError(t, err)

	cycle, _ := world.cycle()
	require.Zero(t, cycle.Idle)
	require.Equal(t, int64(2), world.rowCount())
}

/******************************************
 * Hooks
 ******************************************/

// TestRecommendation_RemovalPathsQueueAReconcile checks that the paths that end a member's place on a list queue
// one reconcile for that list, signed per Collection, and that a change that took nothing away queues none
func TestRecommendation_RemovalPathsQueueAReconcile(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	fixture := membershipFixture{t: t, database: database}
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := newRecommendationTestService()
	owner := newRecommendTestUser("paper", model.AccountTypeWriter)

	reconciles := func() []queue.Task { return tasksNamed(tasks.Drain(), TaskSavedCollectionReconcile) }

	stamp := func(actorID string) string { return actorID + "/stamp" }

	member := func(name string) (string, primitive.ObjectID) {

		actorID := "https://remote.example/users/" + name
		rowID := primitive.NewObjectID()
		fixture.member(owner.UserID, actorID, model.FeatureStateAuthorized, bson.M{"_id": rowID, "featureAuthorization": stamp(actorID)})
		return actorID, rowID
	}

	revoke := func(signer string, target string, authorization string) streams.Document {
		return streams.NewDocument(mapof.Any{"type": "Delete", "actor": signer, "object": mapof.Any{
			"id": authorization, "type": model.ObjectTypeFeatureAuthorization,
			"interactingObject": owner.ActivityPubRecommendsCollectionURL(), "interactionTarget": target,
		}})
	}

	// The queued task names the Collection and carries a signature per Collection
	service.reconcileOwner(session, owner.UserID)
	queued := reconciles()
	require.Len(t, queued, 1)
	require.Equal(t, owner.UserID.Hex(), queued[0].Arguments.GetString("collectionId"))
	require.Equal(t, TaskSavedCollectionReconcile+":"+service.hostname()+":"+owner.UserID.Hex(), queued[0].Signature)

	// An account that revokes its consent: a forgery queues nothing, the real thing queues one
	writer, _ := member("writer")

	require.NoError(t, service.ReceiveFeatureRevocation(session, &owner, revoke("https://remote.example/users/eve", "https://remote.example/users/eve", stamp(writer))))
	require.Empty(t, reconciles())

	require.NoError(t, service.ReceiveFeatureRevocation(session, &owner, revoke(writer, writer, stamp(writer))))
	require.Len(t, reconciles(), 1)

	// Repeating it changes nothing, so it queues nothing
	require.NoError(t, service.ReceiveFeatureRevocation(session, &owner, revoke(writer, writer, stamp(writer))))
	require.Empty(t, reconciles())

	// The owner removing an account that had consented
	columnist, columnistRow := member("columnist")
	require.NoError(t, service.Delete(session, owner.UserID, columnistRow))
	require.Len(t, reconciles(), 1)
	_ = columnist

	// The owner removing an account that never consented queues nothing: it was never carried
	pending := primitive.NewObjectID()
	fixture.member(owner.UserID, "https://remote.example/users/pending", model.FeatureStatePending, bson.M{"_id": pending})
	require.NoError(t, service.Delete(session, owner.UserID, pending))
	require.Empty(t, reconciles())
}
