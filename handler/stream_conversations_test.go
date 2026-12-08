package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/EmissarySocial/emissary/tools/durablestream"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// conversationStore stands in for the ConversationLog collection: one page per User, and a record of
// whose log was asked for
type conversationStore struct {
	pages map[primitive.ObjectID]model.ConversationLogPage
	asked []primitive.ObjectID
}

func (store *conversationStore) load(_ context.Context, userID primitive.ObjectID, after int64, limit int) (model.ConversationLogPage, error) {
	store.asked = append(store.asked, userID)
	return store.pages[userID], nil
}

func newConversationUser() *model.User {
	user := model.NewUser()
	user.UserID = primitive.NewObjectID()
	return &user
}

func serveConversations(t *testing.T, request *http.Request, user *model.User, store *conversationStore) *httptest.ResponseRecorder {

	t.Helper()

	// A nil broker is safe here: a catch-up read never subscribes to wake-ups
	log, waker := newConversationStream(request, nil, user, store.load)
	recorder := httptest.NewRecorder()
	require.NoError(t, durablestream.Serve(recorder, request, log, waker, durablestream.Options{StreamID: "conversations"}))

	return recorder
}

// TestConversationStream_OnlyServesTheSessionUser is the IDOR guard: whatever the request names, the log read
// is the signed-in User's, and the other User's entries never appear in the response
func TestConversationStream_OnlyServesTheSessionUser(t *testing.T) {

	alice, bob := newConversationUser(), newConversationUser()

	store := &conversationStore{pages: map[primitive.ObjectID]model.ConversationLogPage{
		alice.UserID: {Sequence: 1, Earliest: 1, Entries: []model.ConversationLogEntry{{Sequence: 1, CreateDate: 111}}},
		bob.UserID:   {Sequence: 2, Earliest: 1, Entries: []model.ConversationLogEntry{{Sequence: 1, CreateDate: 222}, {Sequence: 2, CreateDate: 333}}},
	}}

	hostile := []struct {
		name   string
		target string
		header map[string]string
	}{
		{name: "plain", target: "/@me/streams/conversations?offset=-1"},
		{name: "userId query", target: "/@me/streams/conversations?offset=-1&userId=" + bob.UserID.Hex()},
		{name: "user query", target: "/@me/streams/conversations?offset=-1&user=" + bob.UserID.Hex()},
		{name: "path", target: "/@" + bob.UserID.Hex() + "/streams/conversations?offset=-1"},
		{name: "header", target: "/@me/streams/conversations?offset=-1", header: map[string]string{
			"X-User-Id": bob.UserID.Hex(), "X-Forwarded-User": bob.UserID.Hex(), "Authorization": "Bearer " + bob.UserID.Hex(),
		}},
	}

	for _, test := range hostile {
		t.Run(test.name, func(t *testing.T) {

			store.asked = nil
			request := httptest.NewRequest(http.MethodGet, test.target, nil)

			for key, value := range test.header {
				request.Header.Set(key, value)
			}

			recorder := serveConversations(t, request, alice, store)

			require.Equal(t, http.StatusOK, recorder.Code)
			require.NotEmpty(t, store.asked)

			for _, asked := range store.asked {
				require.Equal(t, alice.UserID, asked, "only the session's log may be read")
			}

			messages := []map[string]any{}
			require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &messages))
			require.Equal(t, []map[string]any{{"seq": float64(1), "createDate": float64(111)}}, messages)
			require.NotContains(t, recorder.Body.String(), "222")
			require.NotContains(t, recorder.Body.String(), "333")
		})
	}
}

// TestConversationStream_WakerIsTheSessionUsers pins that wake-ups are awaited for the session's User on the
// conversation topic, so one User's entries never wake another User's reader
func TestConversationStream_WakerIsTheSessionUsers(t *testing.T) {

	alice := newConversationUser()
	request := httptest.NewRequest(http.MethodGet, "/@me/streams/conversations?userId="+primitive.NewObjectID().Hex(), nil)

	log, waker := newConversationStream(request, nil, alice, (&conversationStore{}).load)

	require.Equal(t, alice.UserID, log.userID)
	require.Equal(t, alice.UserID, waker.objectID)
	require.Equal(t, realtime.TopicConversationLog, waker.topic)
}

// TestConversationStream_Offsets pins how a reader's offset is treated: entries above it are sent, a bad
// offset is refused, and an offset the log no longer holds is answered with 410
func TestConversationStream_Offsets(t *testing.T) {

	user := newConversationUser()

	store := &conversationStore{pages: map[primitive.ObjectID]model.ConversationLogPage{
		user.UserID: {Sequence: 30, Earliest: 11, Entries: []model.ConversationLogEntry{{Sequence: 29, CreateDate: 1}, {Sequence: 30, CreateDate: 2}}},
	}}

	t.Run("OpaqueOffsetRoundTrips", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/@me/streams/conversations?offset="+durablestream.FormatOffset(28), nil)
		recorder := serveConversations(t, request, user, store)

		require.Equal(t, http.StatusOK, recorder.Code)
		require.Equal(t, durablestream.FormatOffset(30), recorder.Header().Get("Stream-Next-Offset"))
	})

	t.Run("GuessedOffsetIsRefused", func(t *testing.T) {
		for _, offset := range []string{"5", "abc", "-2", "9999999999999999999999999999"} {
			request := httptest.NewRequest(http.MethodGet, "/@me/streams/conversations?offset="+offset, nil)
			recorder := serveConversations(t, request, user, store)
			require.Equal(t, http.StatusBadRequest, recorder.Code, offset)
		}
	})

	t.Run("DroppedOffsetIsGone", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/@me/streams/conversations?offset="+durablestream.FormatOffset(3), nil)
		require.Equal(t, http.StatusGone, serveConversations(t, request, user, store).Code)
	})
}

// TestConversationStream_LoadFailureIsNotAnEmptyLog confirms a failed read is an error, never an empty page
// that would tell a reader nothing changed
func TestConversationStream_LoadFailureIsNotAnEmptyLog(t *testing.T) {

	reader := conversationLogReader{
		userID: primitive.NewObjectID(),
		load: func(context.Context, primitive.ObjectID, int64, int) (model.ConversationLogPage, error) {
			return model.ConversationLogPage{}, errors.New("database is down")
		},
	}

	_, err := reader.Read(context.Background(), 0, 10)
	require.Error(t, err)
}
