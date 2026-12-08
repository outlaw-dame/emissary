package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// conversationLogTasks returns the User behind every AppendConversationLog task the spool holds
func conversationLogTasks(tasks *postcommit.Tasks) []string {

	result := []string{}

	for _, task := range tasks.Drain() {
		if task.Name == "AppendConversationLog" {
			result = append(result, task.Arguments.GetString("userId"))
		}
	}

	return result
}

func newConversationLogNotification(user *model.User, notificationType string, activityID string) model.Notification {
	notification := model.NewNotification()
	notification.UserID = user.UserID
	notification.Type = notificationType
	notification.ActivityID = activityID
	notification.ObjectURL = "https://remote.example/objects/" + activityID
	return notification
}

// TestNotification_DirectMessageAppendsConversationLog pins when the conversation view is told to refresh
// because of a notification: every NEW direct message, including one the User's settings keep quiet, and
// never a refresh of one already saved or a notification of another type
func TestNotification_DirectMessageAppendsConversationLog(t *testing.T) {

	database := newDomainTestDatabase(t)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}

	service := &Notification{ruleService: &Rule{}, host: "https://example.test"}
	activity := streams.NewDocument(mapof.Any{"id": "https://remote.example/activities/1", "type": "Create"})

	t.Run("NotSurfacedStillAppends", func(t *testing.T) {

		user := testRecipient()
		user.NotificationChannels = nil // every channel is off, so nothing surfaces
		notification := newConversationLogNotification(user, model.NotificationTypeDirect, "https://remote.example/activities/quiet")

		require.NoError(t, service.notify(session, user, activity, &notification))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))

		saved := model.NewNotification()
		require.NoError(t, service.LoadByActivityID(session, user.UserID, notification.ActivityID, &saved))
		require.True(t, saved.IsRead(), "a message the User silenced is saved born read")
	})

	t.Run("SurfacedAppendsOnce", func(t *testing.T) {

		user := testRecipient()
		user.NotificationChannels = []string{model.NotificationChannelDirectMessage}
		notification := newConversationLogNotification(user, model.NotificationTypeDirect, "https://remote.example/activities/loud")

		require.NoError(t, service.notify(session, user, activity, &notification))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("RefreshOfAnExistingMessageDoesNot", func(t *testing.T) {

		user := testRecipient()
		first := newConversationLogNotification(user, model.NotificationTypeDirect, "https://remote.example/activities/edited")
		require.NoError(t, service.notify(session, user, activity, &first))
		require.Len(t, conversationLogTasks(tasks), 1)

		again := newConversationLogNotification(user, model.NotificationTypeDirect, "https://remote.example/activities/edited")
		require.NoError(t, service.notify(session, user, activity, &again))
		require.Empty(t, conversationLogTasks(tasks))
	})

	t.Run("OtherTypesDoNot", func(t *testing.T) {

		user := testRecipient()
		user.NotificationChannels = []string{model.NotificationChannelMentionFollowing, model.NotificationChannelMentionNotFollowing}
		notification := newConversationLogNotification(user, model.NotificationTypeMention, "https://remote.example/activities/mention")

		require.NoError(t, service.notify(session, user, activity, &notification))
		require.Empty(t, conversationLogTasks(tasks))
	})
}

// TestNotification_RetractedDirectMessageAppendsConversationLog pins that deleting a direct message tells the
// conversation view, and deleting anything else does not
func TestNotification_RetractedDirectMessageAppendsConversationLog(t *testing.T) {

	database := newDomainTestDatabase(t)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}

	service := &Notification{ruleService: &Rule{}, host: "https://example.test"}
	user := testRecipient()

	save := func(notificationType string, activityID string) model.Notification {
		notification := newConversationLogNotification(user, notificationType, activityID)
		require.NoError(t, service.Save(session, &notification, "test"))
		tasks.Drain()
		return notification
	}

	direct := save(model.NotificationTypeDirect, "https://remote.example/activities/d1")
	require.NoError(t, service.DeleteByActivityID(session, user.UserID, direct.ActivityID, "undo"))
	require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))

	mention := save(model.NotificationTypeMention, "https://remote.example/activities/m1")
	require.NoError(t, service.DeleteByActivityID(session, user.UserID, mention.ActivityID, "undo"))
	require.Empty(t, conversationLogTasks(tasks))

	// Deleting what is already gone announces nothing
	require.NoError(t, service.DeleteByActivityID(session, user.UserID, direct.ActivityID, "undo"))
	require.Empty(t, conversationLogTasks(tasks))

	directByURL := save(model.NotificationTypeDirect, "https://remote.example/activities/d2")
	require.NoError(t, service.DeleteByObjectURL(session, user.UserID, directByURL.ObjectURL, "delete"))
	require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))

	mentionByURL := save(model.NotificationTypeMention, "https://remote.example/activities/m2")
	require.NoError(t, service.DeleteByObjectURL(session, user.UserID, mentionByURL.ObjectURL, "delete"))
	require.Empty(t, conversationLogTasks(tasks))
}

// TestObject_SentDirectMessageAppendsConversationLog pins that sending (or editing) a direct message tells the
// sender's own conversation views, for the sender and nobody else
func TestObject_SentDirectMessageAppendsConversationLog(t *testing.T) {

	database := newDomainTestDatabase(t)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}

	service := &Object{host: "https://example.test"}
	object := model.NewObject()
	object.UserID = primitive.NewObjectID()

	service.publishDirectMessageSent(session, &object)

	require.Equal(t, []string{object.UserID.Hex()}, conversationLogTasks(tasks))
}
