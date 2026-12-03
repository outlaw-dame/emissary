package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	mockdb "github.com/benpate/data-mock"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestNotification_SaveAcceptsEveryType saves one Notification of every type a producer creates.  A
// type missing from the schema's enum is refused at save, and notify() only reports that, so every
// notification of that type would silently vanish.  The list is written out here, not read from
// model.AllNotificationTypes, so a new constant must be added to both.
func TestNotification_SaveAcceptsEveryType(t *testing.T) {

	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	service := NewNotification()

	types := []string{
		model.NotificationTypeDirect,
		model.NotificationTypeMention,
		model.NotificationTypeReply,
		model.NotificationTypeLike,
		model.NotificationTypeDislike,
		model.NotificationTypeAnnounce,
		model.NotificationTypeFollow,
		model.NotificationTypeRecommend,
		model.NotificationTypeFeature,
		model.NotificationTypePoll,
		model.NotificationTypeQuote,
	}

	require.ElementsMatch(t, types, model.AllNotificationTypes())

	for _, notificationType := range types {
		notification := model.NewNotification()
		notification.UserID = primitive.NewObjectID()
		notification.Type = notificationType
		notification.ActivityID = "https://example.com/polls/1#poll-closed"
		notification.ObjectURL = "https://example.com/polls/1"
		require.NoError(t, service.Save(session, &notification, "test"), notificationType)
		require.NotEmpty(t, notification.Channels(), notificationType)
	}
}
