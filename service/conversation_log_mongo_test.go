package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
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

// saveConversationLogRows saves one notification of each given type for the User and drains the spool
func saveConversationLogRows(t *testing.T, service *Notification, session spoolingSession, user *model.User, types ...string) []model.Notification {

	rows := []model.Notification{}

	for index, notificationType := range types {
		notification := newConversationLogNotification(user, notificationType, "https://remote.example/activities/"+primitive.NewObjectID().Hex()+"-"+notificationType)
		notification.ObjectURL = "https://remote.example/objects/shared"
		require.NoError(t, service.Save(session, &notification, "test"), index)
		rows = append(rows, notification)
	}

	session.tasks.Drain()
	return rows
}

// TestNotification_MarkReadAppendsConversationLog pins that clearing unread marks tells the User's other views,
// whichever code path does it, and that a no-op tells nobody
func TestNotification_MarkReadAppendsConversationLog(t *testing.T) {

	database := newDomainTestDatabase(t)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := &Notification{ruleService: &Rule{}, host: "https://example.test"}
	user := testRecipient()

	t.Run("MarkRead", func(t *testing.T) {
		rows := saveConversationLogRows(t, service, session, user, model.NotificationTypeDirect)
		ids := []primitive.ObjectID{rows[0].NotificationID}

		require.NoError(t, service.MarkRead(session, user.UserID, ids, 5))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))

		// Nothing named, or nobody named: nothing to announce
		require.NoError(t, service.MarkRead(session, user.UserID, nil, 5))
		require.NoError(t, service.MarkRead(session, primitive.NilObjectID, ids, 5))
		require.Empty(t, conversationLogTasks(tasks))

		// A message that is already read changes nothing, so it tells nobody
		require.NoError(t, service.MarkRead(session, user.UserID, ids, 6))
		require.Empty(t, conversationLogTasks(tasks))
	})

	t.Run("MarkAllReadForEveryType", func(t *testing.T) {
		saveConversationLogRows(t, service, session, user, model.NotificationTypeDirect)
		require.NoError(t, service.MarkAllRead(session, user.UserID, 5))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("MarkAllReadForTheMentionTab", func(t *testing.T) {
		// The mention tab lists direct messages too (see notificationTabTypes)
		saveConversationLogRows(t, service, session, user, model.NotificationTypeDirect)
		require.NoError(t, service.MarkAllRead(session, user.UserID, 5, model.NotificationTypeMention, model.NotificationTypeReply, model.NotificationTypeDirect))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("MarkAllReadForOtherTabsDoesNot", func(t *testing.T) {
		saveConversationLogRows(t, service, session, user, model.NotificationTypeLike)
		require.NoError(t, service.MarkAllRead(session, user.UserID, 5, model.NotificationTypeLike, model.NotificationTypeDislike))
		require.Empty(t, conversationLogTasks(tasks))
	})
}

// TestNotification_BulkDeleteAppendsConversationLogOnce pins that the Mastodon "clear" and a retracted post
// that took several direct rows with it each tell the conversation views one time, and only when a direct
// message was among them
func TestNotification_BulkDeleteAppendsConversationLogOnce(t *testing.T) {

	database := newDomainTestDatabase(t)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	service := &Notification{ruleService: &Rule{}, host: "https://example.test"}

	t.Run("DeleteByUserID", func(t *testing.T) {
		user := testRecipient()
		saveConversationLogRows(t, service, session, user, model.NotificationTypeDirect, model.NotificationTypeDirect, model.NotificationTypeMention)

		require.NoError(t, service.DeleteByUserID(session, user.UserID, "cleared"))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("DeleteByUserIDWithoutDirectMessages", func(t *testing.T) {
		user := testRecipient()
		saveConversationLogRows(t, service, session, user, model.NotificationTypeMention, model.NotificationTypeLike)

		require.NoError(t, service.DeleteByUserID(session, user.UserID, "cleared"))
		require.Empty(t, conversationLogTasks(tasks))
	})

	t.Run("DeleteByObjectURL", func(t *testing.T) {
		user := testRecipient()
		saveConversationLogRows(t, service, session, user, model.NotificationTypeDirect, model.NotificationTypeDirect)

		require.NoError(t, service.DeleteByObjectURL(session, user.UserID, "https://remote.example/objects/shared", "retracted"))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))
	})

	t.Run("DeleteOne", func(t *testing.T) {
		user := testRecipient()
		rows := saveConversationLogRows(t, service, session, user, model.NotificationTypeDirect, model.NotificationTypeMention)

		// What the Mastodon API and the rule cleanup call
		require.NoError(t, service.Delete(session, &rows[1], "dismissed"))
		require.Empty(t, conversationLogTasks(tasks))

		require.NoError(t, service.Delete(session, &rows[0], "dismissed"))
		require.Equal(t, []string{user.UserID.Hex()}, conversationLogTasks(tasks))
	})
}

// TestUser_DeleteStreamLogsRemovesBoth pins that a deleted User's notification and conversation logs go with them
func TestUser_DeleteStreamLogsRemovesBoth(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	service := &User{}

	gone := model.NewUser()
	kept := model.NewUser()

	for _, user := range []*model.User{&gone, &kept} {
		_, err := queries.AppendConversationLog(session.Context(), session, user.UserID, 1)
		require.NoError(t, err)
		_, err = queries.AppendNotificationLog(session.Context(), session, user.UserID, model.NotificationLogEntry{NotificationID: primitive.NewObjectID(), Type: model.NotificationTypeDirect, CreateDate: 1})
		require.NoError(t, err)
	}

	service.deleteStreamLogs(session, &gone, "test")

	count := func(collection string, user model.User) int64 {
		total, err := database.Collection(collection).CountDocuments(session.Context(), bson.M{"_id": user.UserID})
		require.NoError(t, err)
		return total
	}

	require.Zero(t, count("ConversationLog", gone))
	require.Zero(t, count("NotificationLog", gone))
	require.Equal(t, int64(1), count("ConversationLog", kept), "another User's log stays")
	require.Equal(t, int64(1), count("NotificationLog", kept), "another User's log stays")
}
