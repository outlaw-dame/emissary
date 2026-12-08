package consumer

import (
	"testing"

	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestNotificationLogEntry(t *testing.T) {

	userID := primitive.NewObjectID()
	notificationID := primitive.NewObjectID()

	t.Run("ANotificationThatSurfaced", func(t *testing.T) {
		owner, entry, err := notificationLogEntry(mapof.Any{"userId": userID.Hex(), "notificationId": notificationID.Hex(), "type": "REPLY"})
		require.NoError(t, err)
		require.Equal(t, userID, owner)
		require.Equal(t, notificationID, entry.NotificationID)
		require.Equal(t, "REPLY", entry.Type)
		require.NotZero(t, entry.CreateDate)
	})

	t.Run("ABulkChangeNamesNoNotification", func(t *testing.T) {
		owner, entry, err := notificationLogEntry(mapof.Any{"userId": userID.Hex()})
		require.NoError(t, err)
		require.Equal(t, userID, owner)
		require.True(t, entry.NotificationID.IsZero())
		require.Empty(t, entry.Type)
	})

	t.Run("AMalformedNotificationIDIsRefused", func(t *testing.T) {
		_, _, err := notificationLogEntry(mapof.Any{"userId": userID.Hex(), "notificationId": "not-an-id"})
		require.Error(t, err)
	})

	t.Run("AMissingOrMalformedUserIsRefused", func(t *testing.T) {
		_, _, err := notificationLogEntry(mapof.Any{"notificationId": notificationID.Hex()})
		require.Error(t, err)

		_, _, err = notificationLogEntry(mapof.Any{"userId": "nope"})
		require.Error(t, err)
	})
}
