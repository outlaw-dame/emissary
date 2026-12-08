package service

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run against the local replica set and skip without it.  They recommend only remote accounts,
// so the Recommendation service needs no User or Notification service; the local path's rules are pinned
// without a database in recommendation_test.go.

// newRecommendationTestService returns a Recommendation service for a test database
func newRecommendationTestService() *Recommendation {
	return &Recommendation{remoteProfileService: &RemoteProfile{}, host: "https://local.example"}
}

// TestRecommendation_UniqueIndex refuses a second live row for the same account on the same list, and allows
// one beside a deleted row
func TestRecommendation_UniqueIndex(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.Recommendation(ctx, database))

	collection := database.Collection("Recommendation")
	ownerID := primitive.NewObjectID()
	actorID := "https://remote.example/users/writer"

	row := func(deleteDate int64) bson.M {
		return bson.M{"_id": primitive.NewObjectID(), "userId": ownerID, "actorId": actorID, "removedDate": 0, "deleteDate": deleteDate}
	}

	_, err := collection.InsertOne(ctx, row(0))
	require.NoError(t, err)

	_, err = collection.InsertOne(ctx, row(0))
	require.True(t, mongo.IsDuplicateKeyError(err), "a second live row is refused")

	_, err = collection.InsertOne(ctx, row(12345))
	require.NoError(t, err, "a deleted row does not count")

	// Another list may hold the same account
	other := row(0)
	other["userId"] = primitive.NewObjectID()
	_, err = collection.InsertOne(ctx, other)
	require.NoError(t, err)
}

// TestRecommendation_ConcurrentAddsMakeOneRow adds the same account from several servers at once
func TestRecommendation_ConcurrentAddsMakeOneRow(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	owner := newRecommendTestUser("paper", model.AccountTypeWriter)
	actorID := "https://remote.example/users/writer"

	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			// Each writer gets its own session and service, as a second server would
			session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
			_, err := newRecommendationTestService().Add(session, &owner, actorID, "")
			if err != nil {
				require.True(t, derp.IsConflict(err), "a lost race is a conflict: %v", err)
			}
		})
	}

	wait.Wait()

	count, err := database.Collection("Recommendation").CountDocuments(context.Background(), bson.M{"userId": owner.UserID, "deleteDate": 0})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

// TestRecommendation_AddRemoveDelete walks one row through its life: added (idempotently), noted, removed by the
// account itself (hidden from everyone but the owner), deleted by the owner (kept as a refusal), and never
// added again
func TestRecommendation_AddRemoveDelete(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Recommendation(context.Background(), database))

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := newRecommendationTestService()

	owner := newRecommendTestUser("paper", model.AccountTypeWriter)
	actorID := "https://remote.example/users/writer"

	added, err := service.Add(session, &owner, actorID, "<p>Sharp on cities</p>")
	require.NoError(t, err)
	require.Equal(t, "Sharp on cities", added.Note)
	require.Equal(t, 1, added.Rank)
	require.Len(t, tasks.Drain(), 1, "the remote actor is queued to be read")

	again, err := service.Add(session, &owner, actorID, "ignored")
	require.NoError(t, err)
	require.Equal(t, added.RecommendationID, again.RecommendationID)

	require.NoError(t, service.Update(session, owner.UserID, added.RecommendationID, "Still sharp"))

	// The account removes itself (a remote account cannot yet, so the write is made directly)
	require.NoError(t, queries.RecommendationMarkRemoved(session.Context(), service.collection(session), owner.UserID, actorID, 100, 100))

	visible, err := service.QueryVisible(session, owner.UserID, false)
	require.NoError(t, err)
	require.Empty(t, visible, "nobody but the owner sees a removed row")

	ownerView, err := service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Len(t, ownerView, 1)
	require.True(t, ownerView[0].IsRemoved())
	require.Equal(t, "Still sharp", ownerView[0].Note, "a note edit and a removal both survive")

	// It cannot be added again, before or after the owner deletes it
	_, err = service.Add(session, &owner, actorID, "")
	require.True(t, derp.IsForbidden(err))

	require.NoError(t, service.Delete(session, owner.UserID, added.RecommendationID))

	ownerView, err = service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Empty(t, ownerView)

	_, err = service.Add(session, &owner, actorID, "")
	require.True(t, derp.IsForbidden(err))

	// An ordinary row is removed outright, so it may be added again
	other := "https://remote.example/users/other"
	row, err := service.Add(session, &owner, other, "")
	require.NoError(t, err)
	require.NoError(t, service.Delete(session, owner.UserID, row.RecommendationID))
	_, err = service.Add(session, &owner, other, "")
	require.NoError(t, err)
}

// TestRecommendation_Cap refuses a new row past RecommendationMaxPerOwner with a 422
func TestRecommendation_Cap(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.Recommendation(ctx, database))

	owner := newRecommendTestUser("paper", model.AccountTypeWriter)

	rows := make([]any, 0, RecommendationMaxPerOwner)
	for index := range RecommendationMaxPerOwner {
		rows = append(rows, bson.M{
			"_id":         primitive.NewObjectID(),
			"userId":      owner.UserID,
			"actorId":     "https://remote.example/users/" + primitive.NewObjectID().Hex(),
			"rank":        index + 1,
			"removedDate": 0,
			"createDate":  1,
			"deleteDate":  0,
		})
	}

	_, err := database.Collection("Recommendation").InsertMany(ctx, rows)
	require.NoError(t, err)

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}

	_, err = newRecommendationTestService().Add(session, &owner, "https://remote.example/users/one-too-many", "")
	require.Error(t, err)
	require.True(t, IsRecommendationLimit(err))
}

// TestRecommendation_RefusingRemoteAccount refuses an account whose stored profile refuses, and hides a row
// whose account refused after it was added
func TestRecommendation_RefusingRemoteAccount(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.Recommendation(ctx, database))

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := newRecommendationTestService()
	owner := newRecommendTestUser("paper", model.AccountTypeWriter)

	actorID := "https://remote.example/users/private"

	// Added while it was never read
	_, err := service.Add(session, &owner, actorID, "")
	require.NoError(t, err)

	// RULE: Until its own actor is read, nobody but the owner sees it
	visible, err := service.QueryVisible(session, owner.UserID, false)
	require.NoError(t, err)
	require.Empty(t, visible, "an account never read is not listed for others")

	ownerView, err := service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Len(t, ownerView, 1)
	require.True(t, ownerView[0].IsUnverified)
	require.False(t, ownerView[0].IsHidden())

	// Its profile is read, and refuses
	_, err = database.Collection("RemoteProfile").InsertOne(ctx, bson.M{
		"_id": primitive.NewObjectID(), "actorId": actorID, "discoverable": false, "deleteDate": 0,
	})
	require.NoError(t, err)

	visible, err = service.QueryVisible(session, owner.UserID, false)
	require.NoError(t, err)
	require.Empty(t, visible)

	ownerView, err = service.QueryVisible(session, owner.UserID, true)
	require.NoError(t, err)
	require.Len(t, ownerView, 1)
	require.True(t, ownerView[0].IsOptedOut)

	// A second refusing account cannot be added at all
	_, err = database.Collection("RemoteProfile").InsertOne(ctx, bson.M{
		"_id": primitive.NewObjectID(), "actorId": "https://remote.example/users/marked", "isOptedOut": true, "optOutMarkers": []string{"nobot"}, "deleteDate": 0,
	})
	require.NoError(t, err)

	_, err = service.Add(session, &owner, "https://remote.example/users/marked", "")
	require.True(t, derp.IsForbidden(err))
}

// TestNotifyRecommend_SurfacesOnce pins that a publication cannot turn its list into a stream of pushes: the
// first RECOMMEND surfaces (SSE, log, push), a refresh is silent, a retraction deletes only that pair's
// notification, and adding the same account again saves a notification born read that surfaces nothing
func TestNotifyRecommend_SurfacesOnce(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.Notification(context.Background(), database))

	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}

	ruleService := NewRule()
	service := &Notification{ruleService: &ruleService, followingService: &Following{}, host: "https://local.example"}

	owner := newRecommendTestUser("paper", model.AccountTypeWriter)
	owner.UserID = primitive.NewObjectID()
	recipient := newRecommendTestUser("writer", model.AccountTypeJournalist)
	recipient.UserID = primitive.NewObjectID()
	other := newRecommendTestUser("other", model.AccountTypeJournalist)
	other.UserID = primitive.NewObjectID()

	activityID := recommendActivityID(service.host, owner.UserID, recipient.UserID)

	// First time: saved unread, and surfaced
	require.NoError(t, service.NotifyRecommend(session, &recipient, &owner))
	require.Len(t, tasks.Drain(), 3, "SSE nudge, notification log, and Web Push")

	notification := model.NewNotification()
	require.NoError(t, service.LoadByActivityID(session, recipient.UserID, activityID, &notification))
	require.Equal(t, model.NotificationTypeRecommend, notification.Type)
	require.False(t, notification.IsRead())

	// A refresh keeps the one record and surfaces nothing
	require.NoError(t, service.NotifyRecommend(session, &recipient, &owner))
	require.Empty(t, tasks.Drain(), "a refresh never surfaces")

	count, err := database.Collection("Notification").CountDocuments(context.Background(), bson.M{"userId": recipient.UserID, "deleteDate": 0})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	// Another recipient on the same list is its own notification
	require.NoError(t, service.NotifyRecommend(session, &other, &owner))
	require.Len(t, tasks.Drain(), 3)

	// The owner deletes the row: only that pair's notification goes
	require.NoError(t, service.RetractRecommend(session, owner.UserID, recipient.UserID))
	require.True(t, derp.IsNotFound(service.LoadByActivityID(session, recipient.UserID, activityID, &notification)))
	require.NoError(t, service.LoadByActivityID(session, other.UserID, recommendActivityID(service.host, owner.UserID, other.UserID), &notification))
	require.Equal(t, []notificationLogTask{{userID: recipient.UserID.Hex()}}, notificationLogTasks(tasks), "the unread row that went is announced to its owner alone")

	// Retracting twice changes nothing
	require.NoError(t, service.RetractRecommend(session, owner.UserID, recipient.UserID))
	require.Empty(t, tasks.Drain())

	// Adding the same account again saves a notification born read, and surfaces nothing
	require.NoError(t, service.NotifyRecommend(session, &recipient, &owner))
	require.Empty(t, tasks.Drain(), "a notification already deleted once is not pushed again")

	again := model.NewNotification()
	require.NoError(t, service.LoadByActivityID(session, recipient.UserID, activityID, &again))
	require.True(t, again.IsRead())
}
