package service

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run against the local replica set and skip without it.

// membershipFixture is a database holding publications, their Recommends rows, and the Users who saved them
type membershipFixture struct {
	t        *testing.T
	database *mongo.Database
}

// insert adds one document to a collection
func (fixture membershipFixture) insert(collection string, document bson.M) {
	fixture.t.Helper()
	_, err := fixture.database.Collection(collection).InsertOne(context.Background(), document)
	require.NoError(fixture.t, err)
}

// owner adds a publication, public and indexable unless the changes say otherwise, and returns its id
func (fixture membershipFixture) owner(name string, changes bson.M) primitive.ObjectID {

	ownerID := primitive.NewObjectID()

	document := bson.M{
		"_id": ownerID, "username": name, "displayName": name, "profileUrl": "https://local.example/@" + name,
		"accountType": model.AccountTypeWriter, "isPublic": true, "isIndexable": true, "deleteDate": 0,
	}

	for key, value := range changes {
		document[key] = value
	}

	fixture.insert("User", document)
	return ownerID
}

// member lists a remote account on an owner's list.  state is the account's FEP-7aa9 answer; a profile is stored
// for the account unless it is "unread".
func (fixture membershipFixture) member(ownerID primitive.ObjectID, actorID string, state string, changes bson.M) {

	document := bson.M{
		"_id": primitive.NewObjectID(), "userId": ownerID, "actorId": actorID, "rank": 1, "removedDate": 0, "createDate": 1, "deleteDate": 0,
	}

	if state != "" {
		document["featureState"] = state
	}

	if state == model.FeatureStateAuthorized {
		document["featureAuthorization"] = "https://remote.example/stamps/" + primitive.NewObjectID().Hex()
	}

	for key, value := range changes {
		document[key] = value
	}

	fixture.insert("Recommendation", document)
}

// profile stores the read of a remote account, which is what makes its row visible to anyone but the owner
func (fixture membershipFixture) profile(actorID string, changes bson.M) {

	document := bson.M{"_id": primitive.NewObjectID(), "actorId": actorID, "fetchedDate": 1, "deleteDate": 0}

	for key, value := range changes {
		document[key] = value
	}

	fixture.insert("RemoteProfile", document)
}

// save records that a User saved a Collection
func (fixture membershipFixture) save(userID primitive.ObjectID, ownerID primitive.ObjectID) {
	fixture.insert("SavedCollection", bson.M{"_id": primitive.NewObjectID(), "userId": userID, "collectionId": ownerID.Hex(), "createDate": 1})
}

// TestSavedCollection_MemberActors lists only the accounts a saved Collection may carry right now
func TestSavedCollection_MemberActors(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))

	userService := &User{}
	service := &SavedCollection{
		userService:           userService,
		recommendationService: &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: "https://local.example"},
	}

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const (
		authorized = "https://remote.example/users/authorized"
		shared     = "https://remote.example/users/shared"
		pending    = "https://remote.example/users/pending"
		refused    = "https://remote.example/users/refused"
		never      = "https://remote.example/users/never-asked"
		removed    = "https://remote.example/users/removed"
		optedOut   = "https://remote.example/users/opted-out"
		unread     = "https://remote.example/users/unread"
		other      = "https://remote.example/users/other"
	)

	for _, actorID := range []string{authorized, shared, pending, refused, never, removed, optedOut, other} {
		fixture.profile(actorID, nil)
	}

	fixture.profile(optedOut, bson.M{"discoverable": false})

	paper := fixture.owner("paper", nil)
	review := fixture.owner("review", nil)
	private := fixture.owner("private", bson.M{"isPublic": false})
	moved := fixture.owner("moved", bson.M{"movedTo": "https://elsewhere.example/@moved"})
	deleted := fixture.owner("deleted", bson.M{"deleteDate": 1000})
	standard := fixture.owner("standard", bson.M{"accountType": model.AccountTypeStandard})
	unsaved := fixture.owner("unsaved", nil)

	fixture.member(paper, authorized, model.FeatureStateAuthorized, nil)
	fixture.member(paper, shared, model.FeatureStateAuthorized, nil)
	fixture.member(paper, pending, model.FeatureStatePending, nil)
	fixture.member(paper, refused, model.FeatureStateRefused, nil)
	fixture.member(paper, never, "", nil)
	fixture.member(paper, removed, model.FeatureStateAuthorized, bson.M{"removedDate": 5})
	fixture.member(paper, optedOut, model.FeatureStateAuthorized, nil)
	fixture.member(paper, unread, model.FeatureStateAuthorized, nil)
	fixture.member(review, shared, model.FeatureStateAuthorized, nil)

	// Every member of these lists consented, and none of them counts
	for _, ownerID := range []primitive.ObjectID{private, moved, deleted, standard} {
		fixture.member(ownerID, other, model.FeatureStateAuthorized, nil)
	}

	// A list nobody saved is not read, however good its members are
	fixture.member(unsaved, "https://remote.example/users/unsaved-member", model.FeatureStateAuthorized, nil)

	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()

	for _, ownerID := range []primitive.ObjectID{paper, review, private, moved, deleted, standard} {
		fixture.save(alice, ownerID)
	}

	fixture.save(bob, paper)
	fixture.save(bob, primitive.NewObjectID()) // a Collection whose owner does not exist

	members, err := service.MemberActors(session)
	require.NoError(t, err)

	actors := make([]string, 0, len(members))
	byActor := make(map[string]SavedMember)

	for _, member := range members {
		actors = append(actors, member.ActorID)
		byActor[member.ActorID] = member
	}

	require.Equal(t, []string{authorized, shared}, actors, "only consented, visible members of Collections that can be read, in actor order")

	require.Len(t, byActor[authorized].Sources, 1)
	require.Equal(t, paper, byActor[authorized].Sources[0].OwnerID)
	require.Equal(t, paper.Hex(), byActor[authorized].Sources[0].CollectionID)
	require.ElementsMatch(t, []primitive.ObjectID{alice, bob}, byActor[authorized].Sources[0].SaverIDs)

	// An account two saved Collections name appears once, with both
	require.Len(t, byActor[shared].Sources, 2)

	for _, source := range byActor[shared].Sources {
		switch source.OwnerID {
		case paper:
			require.ElementsMatch(t, []primitive.ObjectID{alice, bob}, source.SaverIDs)
		case review:
			require.Equal(t, []primitive.ObjectID{alice}, source.SaverIDs)
		default:
			t.Fatalf("unexpected Collection %s", source.CollectionID)
		}
	}

	// Unsaving withdraws the Collection from the next pass
	require.NoError(t, service.Unsave(session, alice, review.Hex()))
	require.NoError(t, service.Unsave(session, alice, paper.Hex()))
	require.NoError(t, service.Unsave(session, bob, paper.Hex()))

	members, err = service.MemberActors(session)
	require.NoError(t, err)
	require.Empty(t, members)
}

// TestSavedCollection_MemberActorsFollowsConsentChanges stops listing an account the moment its row changes
func TestSavedCollection_MemberActorsFollowsConsentChanges(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))

	userService := &User{}
	service := &SavedCollection{
		userService:           userService,
		recommendationService: &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: "https://local.example"},
	}

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const actorID = "https://remote.example/users/writer"

	fixture.profile(actorID, nil)
	paper := fixture.owner("paper", nil)
	fixture.member(paper, actorID, model.FeatureStateAuthorized, nil)
	fixture.save(primitive.NewObjectID(), paper)

	count := func() int {
		members, err := service.MemberActors(session)
		require.NoError(t, err)
		return len(members)
	}

	update := func(collection string, filter bson.M, change bson.M) {
		result, err := database.Collection(collection).UpdateMany(context.Background(), filter, bson.M{"$set": change})
		require.NoError(t, err)
		require.NotZero(t, result.MatchedCount)
	}

	require.Equal(t, 1, count())

	update("Recommendation", bson.M{"actorId": actorID}, bson.M{"featureState": model.FeatureStateRefused})
	require.Equal(t, 0, count(), "a refusal removes it")

	update("Recommendation", bson.M{"actorId": actorID}, bson.M{"featureState": model.FeatureStateAuthorized})
	require.Equal(t, 1, count())

	update("RemoteProfile", bson.M{"actorId": actorID}, bson.M{"isOptedOut": true})
	require.Equal(t, 0, count(), "an opt-out marker removes it")

	update("RemoteProfile", bson.M{"actorId": actorID}, bson.M{"isOptedOut": false})
	require.Equal(t, 1, count())

	update("User", bson.M{"_id": paper}, bson.M{"isPublic": false})
	require.Equal(t, 0, count(), "a private owner removes every member")
}

// TestSavedCollection_SaveRewindsMembers checks that saving a Collection clears its accounts' stop points, so
// the new saver gets the posts the reader already read for someone else, and only that
func TestSavedCollection_SaveRewindsMembers(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))
	require.NoError(t, indexsync.CollectionMember(context.Background(), database))

	userService := &User{}
	clock := time.Unix(1_800_000_000, 0)
	service := &SavedCollection{
		userService:           userService,
		recommendationService: &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: "https://local.example"},
		now:                   func() time.Time { return clock },
	}

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const (
		member    = "https://remote.example/users/member"
		pending   = "https://remote.example/users/pending"
		elsewhere = "https://remote.example/users/elsewhere"
	)

	for _, actorID := range []string{member, pending, elsewhere} {
		fixture.profile(actorID, nil)
	}

	paper := fixture.owner("paper", nil)
	other := fixture.owner("other", nil)
	fixture.member(paper, member, model.FeatureStateAuthorized, nil)
	fixture.member(paper, pending, model.FeatureStatePending, nil)
	fixture.member(other, elsewhere, model.FeatureStateAuthorized, nil)

	// Each account has been read, and the host of one of them is failing and waiting out a backoff
	stopPoint := func(actorID string, changes bson.M) {
		document := bson.M{"_id": primitive.NewObjectID(), "actorId": actorID, "status": model.CollectionMemberStatusOK, "nextFetch": int64(100), "failures": 0, "newestPublished": int64(5000), "newestId": actorID + "/latest", "createDate": int64(1)}
		for key, value := range changes {
			document[key] = value
		}
		fixture.insert("CollectionMember", document)
	}

	stopPoint(member, bson.M{"nextFetch": int64(99999999999), "failures": 3, "leaseUntil": int64(99999999999), "leaseOwner": "task-1"})
	stopPoint(pending, nil)
	stopPoint(elsewhere, nil)

	read := func(actorID string) model.CollectionMember {
		var row model.CollectionMember
		require.NoError(t, database.Collection("CollectionMember").FindOne(context.Background(), bson.M{"actorId": actorID}).Decode(&row))
		return row
	}

	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()

	_, created, err := service.Save(session, alice, paper.Hex())
	require.NoError(t, err)
	require.True(t, created)

	// The saved Collection's consenting member starts from its newest post again, and nothing else about its row changes
	row := read(member)
	require.Zero(t, row.NewestPublished)
	require.Empty(t, row.NewestID)
	require.EqualValues(t, 99999999999, row.NextFetch, "the backoff is kept")
	require.Equal(t, 3, row.Failures)
	require.EqualValues(t, 99999999999, row.LeaseUntil, "a read under way is not disturbed")
	require.Equal(t, "task-1", row.LeaseOwner)

	// An account that has not consented, and one that belongs to another Collection, keep their stop points
	require.EqualValues(t, 5000, read(pending).NewestPublished)
	require.EqualValues(t, 5000, read(elsewhere).NewestPublished)

	// Saving it again changes nothing, so a repeated request cannot make the reader go back over the same posts
	_, err = database.Collection("CollectionMember").UpdateOne(context.Background(), bson.M{"actorId": member}, bson.M{"$set": bson.M{"newestPublished": int64(7000), "newestId": "next"}})
	require.NoError(t, err)
	_, created, err = service.Save(session, alice, paper.Hex())
	require.NoError(t, err)
	require.False(t, created)
	require.EqualValues(t, 7000, read(member).NewestPublished)

	// A second User saving it, and the same User saving it again after unsaving, each get their posts too, once
	// the cooldown since the last rewind has passed
	clock = clock.Add(SavedCollectionRewindCooldown)
	_, created, err = service.Save(session, bob, paper.Hex())
	require.NoError(t, err)
	require.True(t, created)
	require.Zero(t, read(member).NewestPublished)

	_, err = database.Collection("CollectionMember").UpdateOne(context.Background(), bson.M{"actorId": member}, bson.M{"$set": bson.M{"newestPublished": int64(8000)}})
	require.NoError(t, err)
	require.NoError(t, service.Unsave(session, alice, paper.Hex()))
	require.EqualValues(t, 8000, read(member).NewestPublished, "unsaving does not touch the stop point")

	// Saving again inside the cooldown still works, and leaves the stop point alone: toggling cannot force a full read
	clock = clock.Add(SavedCollectionRewindCooldown - time.Second)
	_, created, err = service.Save(session, alice, paper.Hex())
	require.NoError(t, err)
	require.True(t, created, "the save itself is not held back")
	require.EqualValues(t, 8000, read(member).NewestPublished)

	require.NoError(t, service.Unsave(session, alice, paper.Hex()))
	clock = clock.Add(time.Second)
	_, created, err = service.Save(session, alice, paper.Hex())
	require.NoError(t, err)
	require.True(t, created)
	require.Zero(t, read(member).NewestPublished)
}

// rewindTestService returns a SavedCollection wired to read members, with a rewind that counts its calls and
// returns the given error
func rewindTestService(calls *int, rewindErr error) *SavedCollection {

	userService := &User{}

	return &SavedCollection{
		userService:           userService,
		recommendationService: &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: "https://local.example"},
		rewind: func(context.Context, data.Collection, []string, int64, int64) (int64, error) {
			*calls++
			return 0, rewindErr
		},
	}
}

// TestSavedCollection_ARewindFailureDoesNotFailTheSave checks that a database fault while rewinding is reported
// and the save still stands
func TestSavedCollection_ARewindFailureDoesNotFailTheSave(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const member = "https://remote.example/users/member"
	fixture.profile(member, nil)
	paper := fixture.owner("paper", nil)
	fixture.member(paper, member, model.FeatureStateAuthorized, nil)

	calls := 0
	service := rewindTestService(&calls, errors.New("the database went away"))
	alice := primitive.NewObjectID()

	saved, created, err := service.Save(session, alice, paper.Hex())
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, paper.Hex(), saved.CollectionID)
	require.Equal(t, 1, calls, "the rewind was tried")

	found, ok, err := service.Find(session, alice, paper.Hex())
	require.NoError(t, err)
	require.True(t, ok, "the row is kept")
	require.Equal(t, saved.SavedCollectionID, found.SavedCollectionID)
}

// TestSavedCollection_NoRewindWithoutTheMemberServices checks that a service that was never given what it needs
// to list members saves, and does not try to rewind
func TestSavedCollection_NoRewindWithoutTheMemberServices(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))
	session := newStreamTokenSession(t, database)

	// A Collection with a consenting member, so a rewind would be attempted if the guard let it
	fixture := membershipFixture{t: t, database: database}
	const member = "https://remote.example/users/member"
	fixture.profile(member, nil)
	paper := fixture.owner("paper", nil)
	fixture.member(paper, member, model.FeatureStateAuthorized, nil)

	for name, build := range map[string]func(calls *int) *SavedCollection{
		"no user service": func(calls *int) *SavedCollection {
			service := rewindTestService(calls, nil)
			service.userService = nil
			return service
		},
		"no recommendation service": func(calls *int) *SavedCollection {
			service := rewindTestService(calls, nil)
			service.recommendationService = nil
			return service
		},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			_, created, err := build(&calls).Save(session, primitive.NewObjectID(), paper.Hex())
			require.NoError(t, err)
			require.True(t, created)
			require.Zero(t, calls)
		})
	}
}

// TestSavedCollection_NoRewindForASaveThatIsBackedOut checks that a save refused at the limit, and one removed
// after racing past it, leave every stop point alone
func TestSavedCollection_NoRewindForASaveThatIsBackedOut(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const member = "https://remote.example/users/member"
	fixture.profile(member, nil)
	paper := fixture.owner("paper", nil)
	fixture.member(paper, member, model.FeatureStateAuthorized, nil)

	calls := 0
	service := rewindTestService(&calls, nil)
	service.SetMaxPerUser(2)

	alice := primitive.NewObjectID()
	saved := database.Collection("SavedCollection")

	insertSave := func() {
		_, err := saved.InsertOne(context.Background(), bson.M{"_id": primitive.NewObjectID(), "userId": alice, "collectionId": primitive.NewObjectID().Hex(), "createDate": 1})
		require.NoError(t, err)
	}

	// Already at the limit: refused before anything is written
	insertSave()
	insertSave()

	_, created, err := service.Save(session, alice, paper.Hex())
	require.Error(t, err)
	require.False(t, created)
	require.Zero(t, calls)

	// One slot free, but a competing save takes it between the write and the check, so this one is removed again
	_, err = saved.DeleteOne(context.Background(), bson.M{"userId": alice})
	require.NoError(t, err)

	service.afterUpsert = insertSave

	_, created, err = service.Save(session, alice, paper.Hex())
	require.Error(t, err)
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
	require.False(t, created)
	require.Zero(t, calls, "a save that was backed out rewinds nothing")

	count, err := saved.CountDocuments(context.Background(), bson.M{"userId": alice, "collectionId": paper.Hex()})
	require.NoError(t, err)
	require.Zero(t, count)

	// With room, the same save does rewind
	service.afterUpsert = nil
	_, err = saved.DeleteOne(context.Background(), bson.M{"userId": alice})
	require.NoError(t, err)

	_, created, err = service.Save(session, alice, paper.Hex())
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, 1, calls)
}
