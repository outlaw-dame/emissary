package service

import (
	"math"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// notificationLogTask is one AppendNotificationLog task the spool holds
type notificationLogTask struct {
	userID         string
	notificationID string
}

// notificationLogTasks returns every AppendNotificationLog task the spool holds, and empties it
func notificationLogTasks(tasks *postcommit.Tasks) []notificationLogTask {

	result := []notificationLogTask{}

	for _, task := range tasks.Drain() {
		if task.Name == "AppendNotificationLog" {
			result = append(result, notificationLogTask{
				userID:         task.Arguments.GetString("userId"),
				notificationID: task.Arguments.GetString("notificationId"),
			})
		}
	}

	return result
}

// saveNotificationRows saves `unread` unread and `read` read notifications of the type for the User, and empties the spool
func saveNotificationRows(t *testing.T, service *Notification, session spoolingSession, user *model.User, notificationType string, unread int, read int) []model.Notification {

	rows := []model.Notification{}

	for index := 0; index < unread+read; index++ {
		notification := newConversationLogNotification(user, notificationType, "https://remote.example/activities/"+primitive.NewObjectID().Hex())
		notification.ObjectURL = "https://remote.example/objects/shared"

		if index >= unread {
			notification.ReadDate = 5
		} else {
			notification.ReadDate = math.MaxInt64
		}

		require.NoError(t, service.Save(session, &notification, "test"))
		rows = append(rows, notification)
	}

	session.tasks.Drain()
	return rows
}

func newNotificationLogTestService(t *testing.T) (*Notification, spoolingSession) {
	database := newDomainTestDatabase(t)
	tasks := postcommit.NewTasks()
	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: tasks}
	return &Notification{ruleService: &Rule{}, host: "https://example.test"}, session
}

// TestNotification_MarkReadAppendsNotificationLog pins that reading notifications on one device moves the unread
// dot on the others: one content-free entry for the User when something was unread, and none when nothing was
func TestNotification_MarkReadAppendsNotificationLog(t *testing.T) {

	service, session := newNotificationLogTestService(t)

	t.Run("UnreadRowsAppendOneEntry", func(t *testing.T) {
		user := testRecipient()
		rows := saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 3, 0)
		ids := []primitive.ObjectID{rows[0].NotificationID, rows[1].NotificationID, rows[2].NotificationID}

		require.NoError(t, service.MarkRead(session, user.UserID, ids, 5))
		require.Equal(t, []notificationLogTask{{userID: user.UserID.Hex()}}, notificationLogTasks(session.tasks), "one entry, naming no notification")
	})

	t.Run("RowsAlreadyReadAppendNothing", func(t *testing.T) {
		user := testRecipient()
		rows := saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 0, 2)

		require.NoError(t, service.MarkRead(session, user.UserID, []primitive.ObjectID{rows[0].NotificationID, rows[1].NotificationID}, 9))
		require.Empty(t, notificationLogTasks(session.tasks))
		require.Empty(t, conversationLogTasks(session.tasks))
	})

	t.Run("AnotherUsersRowsAppendNothing", func(t *testing.T) {
		owner := testRecipient()
		mallory := testRecipient()
		rows := saveNotificationRows(t, service, session, owner, model.NotificationTypeLike, 1, 0)

		require.NoError(t, service.MarkRead(session, mallory.UserID, []primitive.ObjectID{rows[0].NotificationID}, 9))
		require.Empty(t, notificationLogTasks(session.tasks), "neither log is told, because nothing changed")
		require.Empty(t, conversationLogTasks(session.tasks))
	})

	t.Run("NothingNamedAppendsNothing", func(t *testing.T) {
		user := testRecipient()
		require.NoError(t, service.MarkRead(session, user.UserID, nil, 9))
		require.NoError(t, service.MarkRead(session, primitive.NilObjectID, []primitive.ObjectID{primitive.NewObjectID()}, 9))
		require.Empty(t, notificationLogTasks(session.tasks))
	})
}

// TestNotification_MarkAllReadAppendsNotificationLog pins the same for the "mark all read" button, with and
// without the tab's types
func TestNotification_MarkAllReadAppendsNotificationLog(t *testing.T) {

	service, session := newNotificationLogTestService(t)

	t.Run("EveryType", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 2, 0)

		require.NoError(t, service.MarkAllRead(session, user.UserID, 5))
		require.Equal(t, []notificationLogTask{{userID: user.UserID.Hex()}}, notificationLogTasks(session.tasks))
	})

	t.Run("TheTabHasUnreadRows", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 2, 0)

		require.NoError(t, service.MarkAllRead(session, user.UserID, 5, model.NotificationTypeLike))
		require.Equal(t, []notificationLogTask{{userID: user.UserID.Hex()}}, notificationLogTasks(session.tasks))
	})

	t.Run("TheTabHasNone", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 2, 0)

		require.NoError(t, service.MarkAllRead(session, user.UserID, 5, model.NotificationTypeReply))
		require.Empty(t, notificationLogTasks(session.tasks), "the likes are still unread, so the dot has not changed")
	})

	t.Run("NothingUnread", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 0, 2)

		require.NoError(t, service.MarkAllRead(session, user.UserID, 5))
		require.Empty(t, notificationLogTasks(session.tasks))
		require.Empty(t, conversationLogTasks(session.tasks))
	})

	t.Run("OnlyTheCallersRows", func(t *testing.T) {
		user := testRecipient()
		other := testRecipient()
		saveNotificationRows(t, service, session, other, model.NotificationTypeLike, 2, 0)

		require.NoError(t, service.MarkAllRead(session, user.UserID, 5))
		require.Empty(t, notificationLogTasks(session.tasks))

		unread, err := service.HasUnread(session, other.UserID)
		require.NoError(t, err)
		require.True(t, unread, "someone else's rows stay unread")
	})
}

// TestNotification_DeleteAppendsNotificationLog pins that removing an unread notification tells the User's
// other devices, once per call however many rows go, and that removing read ones tells nobody
func TestNotification_DeleteAppendsNotificationLog(t *testing.T) {

	service, session := newNotificationLogTestService(t)
	mine := func(user *model.User) []notificationLogTask {
		return []notificationLogTask{{userID: user.UserID.Hex()}}
	}

	t.Run("OneUnreadRow", func(t *testing.T) {
		user := testRecipient()
		rows := saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 1, 1)

		require.NoError(t, service.Delete(session, &rows[1], "read one"))
		require.Empty(t, notificationLogTasks(session.tasks), "a read row was never lighting the dot")

		require.NoError(t, service.Delete(session, &rows[0], "unread one"))
		require.Equal(t, mine(user), notificationLogTasks(session.tasks))
	})

	t.Run("DeleteByUserIDAnnouncesOnce", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 3, 2)

		require.NoError(t, service.DeleteByUserID(session, user.UserID, "cleared"))
		require.Equal(t, mine(user), notificationLogTasks(session.tasks))
	})

	t.Run("DeleteByUserIDWithOnlyReadRows", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 0, 3)

		require.NoError(t, service.DeleteByUserID(session, user.UserID, "cleared"))
		require.Empty(t, notificationLogTasks(session.tasks))
	})

	t.Run("DeleteByObjectURLAnnouncesOnce", func(t *testing.T) {
		user := testRecipient()
		saveNotificationRows(t, service, session, user, model.NotificationTypeMention, 3, 0)

		require.NoError(t, service.DeleteByObjectURL(session, user.UserID, "https://remote.example/objects/shared", "retracted"))
		require.Equal(t, mine(user), notificationLogTasks(session.tasks))
	})

	t.Run("DeleteByActivityID", func(t *testing.T) {
		user := testRecipient()
		rows := saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 1, 0)

		require.NoError(t, service.DeleteByActivityID(session, user.UserID, rows[0].ActivityID, "undo"))
		require.Equal(t, mine(user), notificationLogTasks(session.tasks))

		// What is already gone announces nothing
		require.NoError(t, service.DeleteByActivityID(session, user.UserID, rows[0].ActivityID, "undo"))
		require.Empty(t, notificationLogTasks(session.tasks))
	})

	t.Run("DeleteFollowByActorAnnouncesOnce", func(t *testing.T) {
		user := testRecipient()

		for index := 0; index < 2; index++ {
			follow := newConversationLogNotification(user, model.NotificationTypeFollow, "https://remote.example/activities/"+primitive.NewObjectID().Hex())
			follow.Actor.ProfileURL = "https://remote.example/@fan"
			follow.ReadDate = math.MaxInt64
			require.NoError(t, service.Save(session, &follow, "test"))
		}

		session.tasks.Drain()

		require.NoError(t, service.DeleteFollowByActor(session, user.UserID, "https://remote.example/@fan", "unfollow"))
		require.Equal(t, mine(user), notificationLogTasks(session.tasks))
	})

	t.Run("DeleteByStreamIDAnnouncesOncePerUser", func(t *testing.T) {
		streamID := primitive.NewObjectID()
		alice := testRecipient()
		bob := testRecipient()
		carol := testRecipient()
		expected := []notificationLogTask{}

		for _, user := range []*model.User{alice, bob} {
			for index := 0; index < 2; index++ {
				notification := newConversationLogNotification(user, model.NotificationTypeLike, "https://remote.example/activities/"+primitive.NewObjectID().Hex())
				notification.StreamID = streamID
				notification.ReadDate = math.MaxInt64
				require.NoError(t, service.Save(session, &notification, "test"))
			}

			expected = append(expected, notificationLogTask{userID: user.UserID.Hex()})
		}

		// Carol's row on the stream is already read, so she hears nothing
		read := newConversationLogNotification(carol, model.NotificationTypeLike, "https://remote.example/activities/carol")
		read.StreamID = streamID
		read.ReadDate = 5
		require.NoError(t, service.Save(session, &read, "test"))
		session.tasks.Drain()

		require.NoError(t, service.DeleteByStreamID(session, streamID, "moved"))
		require.ElementsMatch(t, expected, notificationLogTasks(session.tasks))
	})

	t.Run("DeleteManyAnnouncesOnceAndOnlyForTheOwner", func(t *testing.T) {
		user := testRecipient()
		other := testRecipient()
		rows := saveNotificationRows(t, service, session, user, model.NotificationTypeLike, 3, 0)
		saveNotificationRows(t, service, session, other, model.NotificationTypeLike, 1, 0)

		require.NoError(t, service.DeleteMany(session, rows, "rule"))
		require.Equal(t, mine(user), notificationLogTasks(session.tasks))

		unread, err := service.HasUnread(session, other.UserID)
		require.NoError(t, err)
		require.True(t, unread, "another User's rows are untouched")

		// Nothing to delete announces nothing
		require.NoError(t, service.DeleteMany(session, nil, "rule"))
		require.Empty(t, notificationLogTasks(session.tasks))
	})
}

// TestNotification_UnreadLogEntriesNameTheOwnerOnly pins that a User's change never lands in another User's log
func TestNotification_UnreadLogEntriesNameTheOwnerOnly(t *testing.T) {

	service, session := newNotificationLogTestService(t)
	alice := testRecipient()
	bob := testRecipient()

	saveNotificationRows(t, service, session, alice, model.NotificationTypeLike, 1, 0)
	saveNotificationRows(t, service, session, bob, model.NotificationTypeLike, 1, 0)

	require.NoError(t, service.MarkAllRead(session, alice.UserID, 5))

	tasks := notificationLogTasks(session.tasks)
	require.Len(t, tasks, 1)
	require.Equal(t, alice.UserID.Hex(), tasks[0].userID)
}

// TestNotification_AnnounceChanges_SkipsNoUser pins that a change with no owner is announced to no log, rather
// than to a log keyed by the zero ID
func TestNotification_AnnounceChanges_SkipsNoUser(t *testing.T) {

	service, session := newNotificationLogTestService(t)

	service.announceChanges(session, notificationChanges{primitive.NilObjectID: {unread: true, direct: true}})

	require.Empty(t, notificationLogTasks(session.tasks))
	require.Empty(t, conversationLogTasks(session.tasks))
}
