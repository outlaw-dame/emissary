package handler

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestNotificationLogBatch pins how a stored log becomes what a reader at an offset receives
func TestNotificationLogBatch(t *testing.T) {

	first, second, third := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	log := model.NotificationLogPage{
		Sequence: 7,
		Earliest: 5,
		Entries: []model.NotificationLogEntry{
			{Sequence: 5, NotificationID: first, Type: "LIKE", CreateDate: 1},
			{Sequence: 6, NotificationID: second, Type: "REPLY", CreateDate: 2},
			{Sequence: 7, NotificationID: third, Type: "FOLLOW", CreateDate: 3},
		},
	}

	t.Run("FromBeforeTheOldestRetained", func(t *testing.T) {
		batch := notificationLogBatch(log, 4, 100)
		require.Equal(t, uint64(7), batch.Tail)
		require.Equal(t, uint64(5), batch.Earliest)
		require.Len(t, batch.Messages, 3)
	})

	t.Run("FromTheMiddle", func(t *testing.T) {
		batch := notificationLogBatch(log, 5, 100)
		require.Len(t, batch.Messages, 2)
		require.Equal(t, uint64(6), batch.Messages[0].Sequence)

		message := notificationLogMessage{}
		require.NoError(t, json.Unmarshal(batch.Messages[0].Data, &message))
		require.Equal(t, notificationLogMessage{Sequence: 6, NotificationID: second.Hex(), Type: "REPLY", CreateDate: 2}, message)
	})

	t.Run("ABulkChangeNamesNoNotification", func(t *testing.T) {
		bulk := model.NotificationLogPage{Sequence: 1, Earliest: 1, Entries: []model.NotificationLogEntry{{Sequence: 1, CreateDate: 9}}}
		batch := notificationLogBatch(bulk, 0, 100)
		require.Len(t, batch.Messages, 1)
		require.JSONEq(t, `{"seq":1,"createDate":9}`, string(batch.Messages[0].Data), "no zero ObjectID, nothing but the counters")
	})

	t.Run("Limit", func(t *testing.T) {
		batch := notificationLogBatch(log, 4, 1)
		require.Len(t, batch.Messages, 1)
		require.Equal(t, uint64(5), batch.Messages[0].Sequence)
	})

	t.Run("MetadataOnly", func(t *testing.T) {
		batch := notificationLogBatch(log, 0, 0)
		require.Empty(t, batch.Messages)
		require.Equal(t, uint64(7), batch.Tail)
	})

	t.Run("EmptyLog", func(t *testing.T) {
		batch := notificationLogBatch(model.NotificationLogPage{}, 0, 100)
		require.Empty(t, batch.Messages)
		require.Zero(t, batch.Tail)
		require.Zero(t, batch.Earliest)
	})
}
