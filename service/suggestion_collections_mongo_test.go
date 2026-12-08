package service

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// collectionsFixture inserts publications, remote profiles, and Recommends rows for the collection-count tests
type collectionsFixture struct {
	t        *testing.T
	database *mongo.Database
	now      time.Time
}

func newCollectionsFixture(t *testing.T) *collectionsFixture {
	return &collectionsFixture{t: t, database: newDomainTestDatabase(t), now: time.Now()}
}

func (fixture *collectionsFixture) insert(collection string, document bson.M) {
	fixture.t.Helper()
	document["deleteDate"] = 0
	_, err := fixture.database.Collection(collection).InsertOne(context.Background(), document)
	require.NoError(fixture.t, err)
}

func (fixture *collectionsFixture) remote(name string) string {
	return "https://remote.example/users/" + name
}

// publication adds a public, discoverable writer and returns its ID.  IDs ascend with each call, so a later
// publication is a newer one.
func (fixture *collectionsFixture) publication(name string, email string) primitive.ObjectID {
	userID := primitive.NewObjectID()
	fixture.insert("User", bson.M{
		"_id": userID, "username": name, "displayName": name, "profileUrl": suggestionTestHost + "/@" + name,
		"emailAddress": email, "accountType": model.AccountTypeWriter, "isPublic": true, "isDiscoverable": true,
	})
	return userID
}

// profile adds a remote account that has been read, so a row naming it is visible
func (fixture *collectionsFixture) profile(name string, extra bson.M) {
	document := bson.M{
		"_id": primitive.NewObjectID(), "actorId": fixture.remote(name), "fetchedDate": fixture.now.Unix(),
		"isBot": false, "isOptedOut": false, "sources": bson.M{},
	}
	for key, value := range extra {
		document[key] = value
	}
	fixture.insert("RemoteProfile", document)
}

// list puts accounts on a publication's Recommends list
func (fixture *collectionsFixture) list(owner primitive.ObjectID, names ...string) {
	for _, name := range names {
		fixture.insert("Recommendation", bson.M{"_id": primitive.NewObjectID(), "userId": owner, "actorId": fixture.remote(name), "rank": 1, "removedDate": 0})
	}
}

// captureLog sends zerolog's output to a buffer for the length of the test
func captureLog(t *testing.T) *bytes.Buffer {

	buffer := &bytes.Buffer{}
	previous := log.Logger
	log.Logger = zerolog.New(buffer)
	t.Cleanup(func() { log.Logger = previous })
	return buffer
}

// TestSuggestion_LoadCollectionCounts_OnePersonCountsOnce does not let one person with two publications make an account look widely featured
func TestSuggestion_LoadCollectionCounts_OnePersonCountsOnce(t *testing.T) {

	fixture := newCollectionsFixture(t)
	session := newStreamTokenSession(t, fixture.database)

	first := fixture.publication("first", "same@example.com")
	second := fixture.publication("second", "SAME@example.com")
	third := fixture.publication("third", "other@example.com")
	fourth := fixture.publication("fourth", "") // no email: stands for itself
	fifth := fixture.publication("fifth", "")

	fixture.profile("shared", nil)
	fixture.profile("wide", nil)
	fixture.list(first, "shared", "wide")
	fixture.list(second, "shared")
	fixture.list(third, "wide")
	fixture.list(fourth, "wide")
	fixture.list(fifth, "wide")

	counts, err := newSuggestionTestService(nil).loadCollectionCounts(session, 100, 100)
	require.NoError(t, err)

	require.Equal(t, 1, counts[fixture.remote("shared")], "two publications of one person count once")
	require.Equal(t, 4, counts[fixture.remote("wide")], "first, third, fourth, and fifth are four people")
}

// TestSuggestion_LoadCollectionCounts_CapsKeepTheNewest counts a list started after the cap's worth of older ones, and logs that it stopped
func TestSuggestion_LoadCollectionCounts_CapsKeepTheNewest(t *testing.T) {

	fixture := newCollectionsFixture(t)
	session := newStreamTokenSession(t, fixture.database)
	service := newSuggestionTestService(nil)

	oldest := fixture.publication("oldest", "a@example.com")
	older := fixture.publication("older", "b@example.com")
	newer := fixture.publication("newer", "c@example.com")
	newest := fixture.publication("newest", "d@example.com")

	fixture.profile("old-pick", nil)
	fixture.profile("new-pick", nil)
	fixture.list(oldest, "old-pick")
	fixture.list(older, "old-pick")
	fixture.list(newer, "new-pick")
	fixture.list(newest, "new-pick")

	// Room for every publication and row: nothing is logged
	buffer := captureLog(t)
	counts, err := service.loadCollectionCounts(session, 10, 10)
	require.NoError(t, err)
	require.Equal(t, 2, counts[fixture.remote("old-pick")])
	require.Equal(t, 2, counts[fixture.remote("new-pick")])
	require.Empty(t, buffer.String())

	// Room for two publications: the two newest are read, and the cap is logged
	buffer.Reset()
	counts, err = service.loadCollectionCounts(session, 2, 10)
	require.NoError(t, err)
	require.Equal(t, 2, counts[fixture.remote("new-pick")], "the newest lists count")
	require.Zero(t, counts[fixture.remote("old-pick")], "the oldest lists are what the cap drops")
	require.Contains(t, buffer.String(), "newest publications")

	// Room for two rows: the two newest are read, and the cap is logged
	buffer.Reset()
	counts, err = service.loadCollectionCounts(session, 10, 2)
	require.NoError(t, err)
	require.Equal(t, 2, counts[fixture.remote("new-pick")])
	require.Zero(t, counts[fixture.remote("old-pick")])
	require.Contains(t, buffer.String(), "newest recommendations")
}

// TestSuggestion_LoadCollectionCounts_HiddenPublicationsAndRemovedRows leaves out private, undiscoverable, and removed lists before the cap applies
func TestSuggestion_LoadCollectionCounts_HiddenPublicationsAndRemovedRows(t *testing.T) {

	fixture := newCollectionsFixture(t)
	session := newStreamTokenSession(t, fixture.database)

	visible := fixture.publication("visible", "a@example.com")
	hidden := fixture.publication("hidden", "b@example.com")
	fixture.insert("User", bson.M{"_id": primitive.NewObjectID(), "username": "private", "profileUrl": suggestionTestHost + "/@private", "accountType": model.AccountTypeWriter, "isPublic": false, "isDiscoverable": true})
	_, err := fixture.database.Collection("User").UpdateOne(context.Background(), bson.M{"_id": hidden}, bson.M{"$set": bson.M{"isDiscoverable": false}})
	require.NoError(t, err)

	fixture.profile("a", nil)
	fixture.list(visible, "a")
	fixture.list(hidden, "a")
	fixture.insert("Recommendation", bson.M{"_id": primitive.NewObjectID(), "userId": visible, "actorId": fixture.remote("a"), "rank": 2, "removedDate": fixture.now.Unix()})

	// The cap is one publication: only the visible one is read, so a newer hidden one does not use it up
	counts, err := newSuggestionTestService(nil).loadCollectionCounts(session, 1, 10)
	require.NoError(t, err)
	require.Equal(t, 1, counts[fixture.remote("a")])
}

// TestSuggestion_AddCollections_ThresholdAndConsent adds an account at two lists but not one, ranks a candidate at one, and applies consent on every request, even from a cached count
func TestSuggestion_AddCollections_ThresholdAndConsent(t *testing.T) {

	fixture := newCollectionsFixture(t)
	session := newStreamTokenSession(t, fixture.database)
	service := newSuggestionTestService(nil)

	one := fixture.publication("one", "a@example.com")
	two := fixture.publication("two", "b@example.com")

	fixture.profile("pair", nil)
	fixture.profile("single", nil)
	fixture.profile("known", nil)
	fixture.profile("refuser", nil)
	fixture.list(one, "pair", "single", "known", "refuser")
	fixture.list(two, "pair", "known", "refuser")

	run := func(now time.Time, candidates ...string) *suggestionMerger {
		merger := newSuggestionMerger()
		for _, name := range candidates {
			merger.get(fixture.remote(name))
		}
		require.NoError(t, service.addCollections(session, now, merger))
		return merger
	}

	// Two lists suggest an account on their own; one list does not; one list ranks an account that is already a candidate
	merger := run(fixture.now, "known")
	require.Equal(t, 2, merger.byActor[fixture.remote("pair")].FeaturedInCount)
	require.Equal(t, 2, merger.byActor[fixture.remote("known")].FeaturedInCount)
	require.Equal(t, 2, merger.byActor[fixture.remote("refuser")].FeaturedInCount)
	require.NotContains(t, merger.byActor, fixture.remote("single"), "one list is below SuggestionMinCollections")

	merger = run(fixture.now, "single")
	require.Equal(t, 1, merger.byActor[fixture.remote("single")].FeaturedInCount, "an existing candidate is ranked by a single list")

	// The counts are now cached.  An account that starts refusing is left out at once, though its count is still cached
	_, err := fixture.database.Collection("RemoteProfile").UpdateOne(context.Background(),
		bson.M{"actorId": fixture.remote("refuser")}, bson.M{"$set": bson.M{"discoverable": false}})
	require.NoError(t, err)

	// A list that disappears is not seen until the cache expires
	_, err = fixture.database.Collection("Recommendation").DeleteMany(context.Background(), bson.M{"userId": two})
	require.NoError(t, err)

	merger = run(fixture.now.Add(time.Second))
	require.NotContains(t, merger.byActor, fixture.remote("refuser"), "consent is read on every request")
	require.Equal(t, 2, merger.byActor[fixture.remote("pair")].FeaturedInCount, "the cached count is reused inside the TTL")

	merger = run(fixture.now.Add(suggestionCollectionTTL + time.Second))
	require.NotContains(t, merger.byActor, fixture.remote("pair"), "an expired count is read again")
}

// TestSuggestion_AddCollections_SameForEveryViewer shows two viewers read one set of counts, so nothing about the first viewer is kept for the second
func TestSuggestion_AddCollections_SameForEveryViewer(t *testing.T) {

	fixture := newCollectionsFixture(t)
	session := newStreamTokenSession(t, fixture.database)
	service := newSuggestionTestService(nil)

	one := fixture.publication("one", "a@example.com")
	two := fixture.publication("two", "b@example.com")
	fixture.profile("pair", nil)
	fixture.profile("trio", nil)
	fixture.list(one, "pair", "trio")
	fixture.list(two, "pair", "trio")

	// Each viewer starts with a merger of their own, and what they are handed comes from the same counts
	first := newSuggestionMerger()
	require.NoError(t, service.addCollections(session, fixture.now, first))

	second := newSuggestionMerger()
	require.NoError(t, service.addCollections(session, fixture.now, second))

	require.Equal(t, first.byActor, second.byActor)
	require.Len(t, first.byActor, 2)
	require.Len(t, service.collectionCounts.counts, 2)

	for actorID, count := range service.collectionCounts.counts {
		require.Contains(t, []string{fixture.remote("pair"), fixture.remote("trio")}, actorID)
		require.Equal(t, 2, count)
	}
}
