package handler

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/labstack/echo/v4"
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
		batch := contentFreeLogBatch(log, 2, 100)
		require.Equal(t, uint64(4), batch.Tail)
		require.Equal(t, uint64(2), batch.Earliest)
		require.Len(t, batch.Messages, 2)
		require.Equal(t, uint64(3), batch.Messages[0].Sequence)

		fields := map[string]any{}
		require.NoError(t, json.Unmarshal(batch.Messages[0].Data, &fields))
		require.Equal(t, map[string]any{"seq": float64(3), "createDate": float64(30)}, fields)
	})

	t.Run("Limit", func(t *testing.T) {
		batch := contentFreeLogBatch(log, 0, 1)
		require.Len(t, batch.Messages, 1)
		require.Equal(t, uint64(2), batch.Messages[0].Sequence)
	})

	t.Run("PastTheTail", func(t *testing.T) {
		batch := contentFreeLogBatch(log, 9, 100)
		require.Empty(t, batch.Messages)
		require.Equal(t, uint64(4), batch.Tail)
	})

	t.Run("EmptyLog", func(t *testing.T) {
		batch := contentFreeLogBatch(model.AccessLogPage{}, 0, 100)
		require.Empty(t, batch.Messages)
		require.Zero(t, batch.Tail)
		require.Zero(t, batch.Earliest)
	})
}

// TestRefuseAccessStream pins the answer to a session with no Identity: a bare 401, never the 303 to /signin
// that an Unauthorized error becomes, because the reader is a script that cannot sign in
func TestRefuseAccessStream(t *testing.T) {

	request := httptest.NewRequest(http.MethodGet, "/@guest/streams/access?offset=now", nil)
	recorder := httptest.NewRecorder()

	require.NoError(t, refuseAccessStream(echo.New().NewContext(request, recorder)))
	require.Equal(t, http.StatusUnauthorized, recorder.Code)
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Empty(t, recorder.Header().Get("Location"))
}
