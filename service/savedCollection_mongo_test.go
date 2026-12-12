package service

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run against the local replica set and skip without it.

func newSavedCollectionTestDatabase(t *testing.T) *mongo.Database {
	t.Helper()
	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))
	return database
}

func countSavedRows(t *testing.T, database *mongo.Database, filter bson.M) int64 {
	t.Helper()
	count, err := database.Collection("SavedCollection").CountDocuments(context.Background(), filter)
	require.NoError(t, err)
	return count
}

// TestSavedCollection_UniqueIndex refuses a second row for the same User and Collection
func TestSavedCollection_UniqueIndex(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	ctx := context.Background()
	collection := database.Collection("SavedCollection")

	userID := primitive.NewObjectID()
	collectionID := primitive.NewObjectID().Hex()
	row := func() bson.M {
		return bson.M{"_id": primitive.NewObjectID(), "userId": userID, "collectionId": collectionID, "createDate": 1}
	}

	_, err := collection.InsertOne(ctx, row())
	require.NoError(t, err)

	_, err = collection.InsertOne(ctx, row())
	require.True(t, mongo.IsDuplicateKeyError(err), "a second row for the same Collection is refused")

	// A different User may save the same Collection
	_, err = collection.InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "userId": primitive.NewObjectID(), "collectionId": collectionID, "createDate": 1})
	require.NoError(t, err)
}

// TestSavedCollection_SaveIsIdempotent saves twice and keeps one row with the first date
func TestSavedCollection_SaveIsIdempotent(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	userID := primitive.NewObjectID()
	collectionID := primitive.NewObjectID().Hex()

	first, created, err := service.Save(session, userID, collectionID)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, userID, first.UserID)
	require.Equal(t, collectionID, first.CollectionID)
	require.False(t, first.SavedCollectionID.IsZero())

	// Upper case names the same Collection
	second, created, err := service.Save(session, userID, strings.ToUpper(collectionID))
	require.NoError(t, err)
	require.False(t, created)
	require.Equal(t, first, second)

	require.Equal(t, int64(1), countSavedRows(t, database, bson.M{"userId": userID}))
}

// TestSavedCollection_ConcurrentSavesMakeOneRow saves one Collection from several servers at once
func TestSavedCollection_ConcurrentSavesMakeOneRow(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)

	userID := primitive.NewObjectID()
	collectionID := primitive.NewObjectID().Hex()

	var wait sync.WaitGroup
	var lock sync.Mutex
	createdCount := 0
	ids := map[primitive.ObjectID]bool{}

	for range 8 {
		wait.Go(func() {
			// Each writer gets its own session and service, as a second server would
			session := newStreamTokenSession(t, database)
			saved, created, err := (&SavedCollection{}).Save(session, userID, collectionID)
			require.NoError(t, err)

			lock.Lock()
			defer lock.Unlock()
			if created {
				createdCount++
			}
			ids[saved.SavedCollectionID] = true
		})
	}

	wait.Wait()

	require.Equal(t, int64(1), countSavedRows(t, database, bson.M{"userId": userID}))
	require.Equal(t, 1, createdCount, "exactly one writer created the row")
	require.Len(t, ids, 1, "every writer saw the same row")
}

// TestSavedCollection_Cap refuses the first new Collection past the limit, and still accepts a repeat
func TestSavedCollection_Cap(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	ctx := context.Background()
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	userID := primitive.NewObjectID()
	rows := make([]any, 0, SavedCollectionMaxPerUser)
	var first string

	for index := range SavedCollectionMaxPerUser {
		id := primitive.NewObjectID().Hex()
		if index == 0 {
			first = id
		}
		rows = append(rows, bson.M{"_id": primitive.NewObjectID(), "userId": userID, "collectionId": id, "createDate": 1})
	}

	_, err := database.Collection("SavedCollection").InsertMany(ctx, rows)
	require.NoError(t, err)

	_, created, err := service.Save(session, userID, primitive.NewObjectID().Hex())
	require.Error(t, err)
	require.False(t, created)
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
	require.Equal(t, int64(SavedCollectionMaxPerUser), countSavedRows(t, database, bson.M{"userId": userID}))

	_, created, err = service.Save(session, userID, first)
	require.NoError(t, err, "saving again at the limit succeeds")
	require.False(t, created)

	// The limit is per User
	_, created, err = service.Save(session, primitive.NewObjectID(), primitive.NewObjectID().Hex())
	require.NoError(t, err)
	require.True(t, created)
}

// TestSavedCollection_CapHoldsUnderConcurrency races new saves from near the limit.  Every writer passes the
// early count, so only the count after the write keeps the User at the limit.  Any number of writers may back
// out, but the rows left never pass the limit, and each writer that was told "saved" has a row.
func TestSavedCollection_CapHoldsUnderConcurrency(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	ctx := context.Background()

	userID := primitive.NewObjectID()
	const room = 3
	const writers = 24

	rows := make([]any, 0, SavedCollectionMaxPerUser)

	for range SavedCollectionMaxPerUser - room {
		rows = append(rows, bson.M{"_id": primitive.NewObjectID(), "userId": userID, "collectionId": primitive.NewObjectID().Hex(), "createDate": 1})
	}

	_, err := database.Collection("SavedCollection").InsertMany(ctx, rows)
	require.NoError(t, err)

	var wait sync.WaitGroup
	var lock sync.Mutex
	accepted := map[string]bool{}
	start := make(chan struct{})

	for range writers {
		wait.Go(func() {
			session := newStreamTokenSession(t, database)
			collectionID := primitive.NewObjectID().Hex()

			<-start
			_, created, err := (&SavedCollection{}).Save(session, userID, collectionID)

			if err != nil {
				require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
				return
			}

			require.True(t, created)
			lock.Lock()
			accepted[collectionID] = true
			lock.Unlock()
		})
	}

	close(start)
	wait.Wait()

	require.LessOrEqual(t, countSavedRows(t, database, bson.M{"userId": userID}), int64(SavedCollectionMaxPerUser), "the limit is never passed")

	for collectionID := range accepted {
		require.Equal(t, int64(1), countSavedRows(t, database, bson.M{"userId": userID, "collectionId": collectionID}), "a save the caller was told succeeded is stored")
	}
}

// TestSavedCollection_UnsaveOnlyTouchesTheCaller proves another User's save of the same Collection stays
func TestSavedCollection_UnsaveOnlyTouchesTheCaller(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()
	shared := primitive.NewObjectID().Hex()
	alicesOther := primitive.NewObjectID().Hex()

	for _, save := range []struct {
		user       primitive.ObjectID
		collection string
	}{{alice, shared}, {bob, shared}, {alice, alicesOther}} {
		_, _, err := service.Save(session, save.user, save.collection)
		require.NoError(t, err)
	}

	require.NoError(t, service.Unsave(session, alice, shared))
	require.NoError(t, service.Unsave(session, alice, shared), "unsaving twice succeeds")

	_, found, err := service.Find(session, alice, shared)
	require.NoError(t, err)
	require.False(t, found)

	_, found, err = service.Find(session, bob, shared)
	require.NoError(t, err)
	require.True(t, found, "another User's save is untouched")

	_, found, err = service.Find(session, alice, alicesOther)
	require.NoError(t, err)
	require.True(t, found, "other Collections are untouched")
}

// TestSavedCollection_QueryPage pages newest first, with no overlap, and never shows another User's rows
func TestSavedCollection_QueryPage(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	userID := primitive.NewObjectID()
	other := primitive.NewObjectID()

	// _id carries the order, so insert rows with increasing ids
	saved := make([]string, 0, 5)
	for range 5 {
		id := primitive.NewObjectID().Hex()
		saved = append(saved, id)
		_, _, err := service.Save(session, userID, id)
		require.NoError(t, err)

		_, _, err = service.Save(session, other, primitive.NewObjectID().Hex())
		require.NoError(t, err)
	}

	ids := func(rows []model.SavedCollection) []string {
		result := make([]string, 0, len(rows))
		for _, row := range rows {
			require.Equal(t, userID, row.UserID, "only the caller's rows")
			result = append(result, row.CollectionID)
		}
		return result
	}

	page1, more, err := service.QueryPage(session, userID, primitive.NilObjectID, 2)
	require.NoError(t, err)
	require.True(t, more)
	require.Equal(t, []string{saved[4], saved[3]}, ids(page1))

	page2, more, err := service.QueryPage(session, userID, page1[len(page1)-1].SavedCollectionID, 2)
	require.NoError(t, err)
	require.True(t, more)
	require.Equal(t, []string{saved[2], saved[1]}, ids(page2))

	page3, more, err := service.QueryPage(session, userID, page2[len(page2)-1].SavedCollectionID, 2)
	require.NoError(t, err)
	require.False(t, more)
	require.Equal(t, []string{saved[0]}, ids(page3))

	// An oversized limit is held to the page maximum, and a User with nothing saved gets an empty page
	all, more, err := service.QueryPage(session, userID, primitive.NilObjectID, 10000)
	require.NoError(t, err)
	require.False(t, more)
	require.Len(t, all, 5)

	none, more, err := service.QueryPage(session, primitive.NewObjectID(), primitive.NilObjectID, 2)
	require.NoError(t, err)
	require.False(t, more)
	require.Empty(t, none)
}

// TestSavedCollection_Counts totals saves per Collection across Users, in one query
func TestSavedCollection_Counts(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	popular := primitive.NewObjectID().Hex()
	single := primitive.NewObjectID().Hex()
	nobody := primitive.NewObjectID().Hex()
	notAsked := primitive.NewObjectID().Hex()

	for range 3 {
		_, _, err := service.Save(session, primitive.NewObjectID(), popular)
		require.NoError(t, err)
	}

	for _, id := range []string{single, notAsked} {
		_, _, err := service.Save(session, primitive.NewObjectID(), id)
		require.NoError(t, err)
	}

	counts, err := service.Counts(session, []string{popular, single, nobody, "not-an-id", strings.ToUpper(single)})
	require.NoError(t, err)
	require.Equal(t, map[string]int{popular: 3, single: 1}, counts)

	counts, err = service.Counts(session, nil)
	require.NoError(t, err)
	require.Empty(t, counts)
}

// TestSavedCollection_Deletes scopes DeleteByUserID and DeleteByCollectionID
func TestSavedCollection_Deletes(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()
	one := primitive.NewObjectID().Hex()
	two := primitive.NewObjectID().Hex()

	for _, save := range []struct {
		user       primitive.ObjectID
		collection string
	}{{alice, one}, {alice, two}, {bob, one}, {bob, two}} {
		_, _, err := service.Save(session, save.user, save.collection)
		require.NoError(t, err)
	}

	require.NoError(t, service.DeleteByUserID(session, alice))
	require.Equal(t, int64(0), countSavedRows(t, database, bson.M{"userId": alice}))
	require.Equal(t, int64(2), countSavedRows(t, database, bson.M{"userId": bob}))

	require.NoError(t, service.DeleteByCollectionID(session, one))
	require.Equal(t, int64(0), countSavedRows(t, database, bson.M{"collectionId": one}))
	require.Equal(t, int64(1), countSavedRows(t, database, bson.M{"collectionId": two}))

	// A zero User deletes nothing, and a bad Collection id is refused
	require.NoError(t, service.DeleteByUserID(session, primitive.NilObjectID))
	require.Error(t, service.DeleteByCollectionID(session, ""))
	require.Equal(t, int64(1), countSavedRows(t, database, bson.M{}))
}

// TestSavedCollection_RejectsInvalidIDs writes nothing for a bad Collection id or User
func TestSavedCollection_RejectsInvalidIDs(t *testing.T) {

	database := newSavedCollectionTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}
	userID := primitive.NewObjectID()

	bad := []string{
		"",
		"   ",
		"not-hex",
		`{"$ne": ""}`,
		"$ne",
		"zzzzzzzzzzzzzzzzzzzzzzzz",
		primitive.NewObjectID().Hex() + "0",
		primitive.NewObjectID().Hex()[:23],
		" " + primitive.NewObjectID().Hex(),
		strings.Repeat("a", 5000),
	}

	for _, id := range bad {
		_, created, err := service.Save(session, userID, id)
		require.Error(t, err, id)
		require.False(t, created)
		require.Equal(t, http.StatusBadRequest, derp.ErrorCode(err), id)
		require.Error(t, service.Unsave(session, userID, id), id)

		_, found, err := service.Find(session, userID, id)
		require.NoError(t, err)
		require.False(t, found, id)
	}

	_, _, err := service.Save(session, primitive.NilObjectID, primitive.NewObjectID().Hex())
	require.Error(t, err)

	require.Equal(t, int64(0), countSavedRows(t, database, bson.M{}))
}
