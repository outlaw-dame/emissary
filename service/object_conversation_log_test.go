package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	mockdb "github.com/benpate/data-mock"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestObject_SendAndEditAnnounceNotesOnly pins that a sent or edited direct Note tells the sender's conversation
// views, and a poll (a Question) does not.  A poll is not shown as a message in the view, so it has no entry.
func TestObject_SendAndEditAnnounceNotesOnly(t *testing.T) {

	objectService, _ := newTestObjectServices()
	tasks := postcommit.NewTasks()
	mock, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)
	session := spoolingSession{Session: mock, tasks: tasks}

	userID := primitive.NewObjectID()

	t.Run("SendingANote", func(t *testing.T) {
		_, _, err := objectService.CreateAddressed(session, userID, newTestNoteActivity(userID, "https://remote.example/@bob"))
		require.NoError(t, err)
		require.Equal(t, []string{userID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("SendingAPoll", func(t *testing.T) {
		activity := newTestNoteActivity(userID, "https://remote.example/@bob")
		question := activity.Object().Map()
		question[vocab.PropertyType] = vocab.ActivityTypeQuestion
		activity.SetProperty(vocab.PropertyObject, question)

		_, _, err := objectService.CreateAddressed(session, userID, activity)
		require.NoError(t, err)
		require.Empty(t, conversationLogTasks(tasks))
	})

	t.Run("EditingANote", func(t *testing.T) {
		message := sendTestDirectMessage(t, objectService, session, userID, "https://remote.example/@bob")
		tasks.Drain()

		calls := make([]editCall, 0)
		objectService.editValue = fakeEditValue(&calls, true)

		_, err := objectService.EditAddressed(session, &message, NewDirectNoteEdit("<p>edited</p>", "", time.Now()))
		require.NoError(t, err)
		require.Equal(t, []string{userID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("EditingAPoll", func(t *testing.T) {
		poll := model.NewObject()
		poll.UserID = userID
		poll.Value = mapof.Any{
			vocab.PropertyType:         vocab.ActivityTypeQuestion,
			vocab.PropertyID:           "https://example.com/@" + userID.Hex() + "/pub/objects/" + poll.ObjectID.Hex(),
			vocab.PropertyAttributedTo: "https://example.com/@" + userID.Hex(),
			vocab.PropertyTo:           []any{"https://remote.example/@bob"},
			vocab.PropertyOneOf: []any{
				map[string]any{vocab.PropertyName: "yes"},
				map[string]any{vocab.PropertyName: "no"},
			},
		}
		require.False(t, streams.NewDocument(poll.Value).IsPublic())

		calls := make([]editCall, 0)
		objectService.editValue = fakeEditValue(&calls, true)

		_, err := objectService.EditAddressed(session, &poll, NewDirectNoteEdit("<p>edited</p>", "", time.Now()))
		require.NoError(t, err)
		require.Empty(t, conversationLogTasks(tasks))
	})
}
