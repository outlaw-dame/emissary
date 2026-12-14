package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// newUserDeleteTestService returns a User service wired with every service that Delete calls.
// The webhook session refuses to open, and closes the returned channel when Delete asks for it.
func newUserDeleteTestService() (User, <-chan struct{}) {

	webhookCalled := make(chan struct{})

	webhookService := &Webhook{
		newSession: func(time.Duration) (data.Session, context.CancelFunc, error) {
			close(webhookCalled)
			return nil, nil, derp.Internal("test", "Webhooks are not delivered in this test")
		},
	}

	return User{
		annotationService:      &Annotation{},
		domainService:          &Domain{},
		folderService:          &Folder{},
		followerService:        &Follower{},
		featureAuthService:     &FeatureAuthorization{},
		followingService:       &Following{},
		keyService:             &EncryptionKey{},
		newsFeedService:        &NewsFeed{},
		outboxService:          &Outbox{},
		quoteAuthService:       &QuoteAuthorization{},
		recommendationService:  &Recommendation{},
		responseService:        &Response{},
		ruleService:            &Rule{},
		savedCollectionService: &SavedCollection{},
		searchResultService:    &SearchResult{},
		streamService:          &Stream{},
		suggestionService:      &Suggestion{},
		tagFollowService:       &TagFollow{},
		userConnectionService:  &UserConnection{},
		webhookService:         webhookService,
	}, webhookCalled
}

// TestUserDelete_DeletesOnlyTheOwnersAnnotations runs Delete against a real MongoDB, and confirms
// that the deleted User's notes go with them while another User's notes on the same URL stay.
func TestUserDelete_DeletesOnlyTheOwnersAnnotations(t *testing.T) {

	_, session := newReplicaSetSession(t)
	service, webhookCalled := newUserDeleteTestService()

	owner := model.NewUser()
	owner.UserID = primitive.NewObjectID()
	owner.Username = "owner"
	owner.ProfileURL = "https://example.test/@owner"
	require.NoError(t, session.Collection("User").Save(&owner, "test setup"))

	otherUserID := primitive.NewObjectID()

	insert := func(userID primitive.ObjectID, url string) {
		annotation := model.NewAnnotation()
		annotation.UserID = userID
		annotation.URL = url
		annotation.Type = model.AnnotationTypeDocument
		annotation.Content = "private note"
		require.NoError(t, session.Collection("Annotation").Save(&annotation, "test setup"))
	}

	insert(owner.UserID, "https://example.test/notes/1")
	insert(owner.UserID, "https://example.test/notes/2")
	insert(otherUserID, "https://example.test/notes/1")

	require.NoError(t, service.Delete(session, &owner, "test"))

	// Wait for the user:delete webhook, so its goroutine does not outlive the test
	select {
	case <-webhookCalled:
	case <-time.After(5 * time.Second):
		t.Fatal("Delete never sent the user:delete webhook")
	}

	count := func(userID primitive.ObjectID) int64 {
		result, err := session.Collection("Annotation").Count(exp.Equal("userId", userID).AndEqual("deleteDate", 0))
		require.NoError(t, err)
		return result
	}

	require.Zero(t, count(owner.UserID))
	require.Equal(t, int64(1), count(otherUserID))
}

// TestUserDelete_DeletesSavedCollections removes what the User saved and every save of the User's own
// Collection, and leaves other Users' saves of other Collections alone
func TestUserDelete_DeletesSavedCollections(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(t.Context(), database))

	session := newStreamTokenSession(t, database)
	service := &SavedCollection{}

	ownerID := primitive.NewObjectID()
	fanID := primitive.NewObjectID()
	otherCollection := primitive.NewObjectID().Hex()

	save := func(userID primitive.ObjectID, collectionID string) {
		_, _, err := service.Save(session, userID, collectionID)
		require.NoError(t, err)
	}

	save(ownerID, otherCollection) // the owner's own save
	save(fanID, ownerID.Hex())     // someone else's save of the owner's Collection
	save(fanID, otherCollection)   // someone else's save of another Collection

	// Delete's two cleanup calls, as User.Delete makes them
	require.NoError(t, service.DeleteByUserID(session, ownerID))
	require.NoError(t, service.DeleteByCollectionID(session, ownerID.Hex()))

	rows, _, err := service.QueryPage(session, fanID, primitive.NilObjectID, 10)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	require.Equal(t, otherCollection, rows[0].CollectionID)

	_, found, err := service.Find(session, ownerID, otherCollection)
	require.NoError(t, err)
	require.False(t, found)
}
