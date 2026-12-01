package handler

import (
	"encoding/json"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestAccessLogBatch pins how a stored access log becomes what a reader at an offset receives, and that a
// message carries only its number and date: never which Circle or Product changed
func TestAccessLogBatch(t *testing.T) {

	log := model.AccessLogPage{
		Sequence: 4,
		Earliest: 2,
		Entries: []model.AccessLogEntry{
			{Sequence: 2, CreateDate: 20},
			{Sequence: 3, CreateDate: 30},
			{Sequence: 4, CreateDate: 40},
		},
	}

	t.Run("FromTheMiddle", func(t *testing.T) {
		batch := accessLogBatch(log, 2, 100)
		require.Equal(t, uint64(4), batch.Tail)
		require.Equal(t, uint64(2), batch.Earliest)
		require.Len(t, batch.Messages, 2)
		require.Equal(t, uint64(3), batch.Messages[0].Sequence)

		fields := map[string]any{}
		require.NoError(t, json.Unmarshal(batch.Messages[0].Data, &fields))
		require.Equal(t, map[string]any{"seq": float64(3), "createDate": float64(30)}, fields)
	})

	t.Run("Limit", func(t *testing.T) {
		batch := accessLogBatch(log, 0, 1)
		require.Len(t, batch.Messages, 1)
		require.Equal(t, uint64(2), batch.Messages[0].Sequence)
	})

	t.Run("PastTheTail", func(t *testing.T) {
		batch := accessLogBatch(log, 9, 100)
		require.Empty(t, batch.Messages)
		require.Equal(t, uint64(4), batch.Tail)
	})

	t.Run("EmptyLog", func(t *testing.T) {
		batch := accessLogBatch(model.AccessLogPage{}, 0, 100)
		require.Empty(t, batch.Messages)
		require.Zero(t, batch.Tail)
		require.Zero(t, batch.Earliest)
	})
}
