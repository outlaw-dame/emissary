package mastodon

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// TestReadPollChoices reads choices the ways Mastodon clients send them
func TestReadPollChoices(t *testing.T) {

	request := httptest.NewRequest(http.MethodPost, "/api/v1/polls/1/votes", strings.NewReader(`{"choices":[2,"0"]}`))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	choices, err := readPollChoices(request)
	require.NoError(t, err)
	require.Equal(t, []int{0, 2}, choices)

	request = httptest.NewRequest(http.MethodPost, "/api/v1/polls/1/votes", strings.NewReader("choices[]=1&choices[]=3"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	choices, err = readPollChoices(request)
	require.NoError(t, err)
	require.Equal(t, []int{1, 3}, choices)

	request = httptest.NewRequest(http.MethodPost, "/api/v1/polls/1/votes?choices[]=0", nil)
	choices, err = readPollChoices(request)
	require.NoError(t, err)
	require.Equal(t, []int{0}, choices)

	request = httptest.NewRequest(http.MethodPost, "/api/v1/polls/1/votes", strings.NewReader(`{"choices":["tea"]}`))
	request.Header.Set("Content-Type", "application/json")
	_, err = readPollChoices(request)
	require.Error(t, err)
}

// TestApplyPollEdit follows Mastodon: no poll removes it, new choices reset it, same choices keep votes
func TestApplyPollEdit(t *testing.T) {

	original := model.StreamPoll{Options: []string{"a", "b"}, EndDate: 100}

	stream := model.NewStream()
	stream.Poll = original
	require.False(t, applyPollEdit(&stream, model.StreamPoll{Options: []string{"a", "b"}, HideTotals: true, EndDate: 999}))
	require.Equal(t, int64(100), stream.Poll.EndDate)
	require.True(t, stream.Poll.HideTotals)

	stream.Poll = original
	require.True(t, applyPollEdit(&stream, model.StreamPoll{Options: []string{"a", "c"}, EndDate: 999}))
	require.Equal(t, int64(999), stream.Poll.EndDate)

	stream.Poll = original
	require.True(t, applyPollEdit(&stream, model.StreamPoll{}))
	require.True(t, stream.Poll.IsEmpty())

	stream.Poll = model.StreamPoll{}
	require.False(t, applyPollEdit(&stream, model.StreamPoll{}))
	require.False(t, applyPollEdit(&stream, original))
	require.Equal(t, original.Options, stream.Poll.Options)
}

// TestApplyRemotePoll puts a remote Question's poll on its Status with an ID that names the Question
func TestApplyRemotePoll(t *testing.T) {

	document := streams.NewDocument(mapof.Any{
		"id":          "https://remote.example/statuses/1",
		"type":        "Question",
		"votersCount": 5,
		"oneOf": []any{
			mapof.Any{"type": "Note", "name": "Yes", "replies": mapof.Any{"totalItems": 3}},
			mapof.Any{"type": "Note", "name": "No", "replies": mapof.Any{"totalItems": 2}},
		},
	})

	status := object.Status{}
	applyRemotePoll(&status, document)

	require.NotNil(t, status.Poll)
	require.Equal(t, model.EncodeRemoteStatusID("https://remote.example/statuses/1"), status.Poll.ID)
	require.Equal(t, "https://remote.example/statuses/1", pollBallotID(status.Poll.ID))
	require.Equal(t, 5, status.Poll.VotersCount)
	require.Equal(t, 5, status.Poll.VotesCount)
	require.Equal(t, "Yes", status.Poll.Options[0].Title)
	require.Equal(t, 3, status.Poll.Options[0].VotesCount)
	require.False(t, status.Poll.Voted)
	require.NotNil(t, status.Poll.OwnVotes)

	note := object.Status{}
	applyRemotePoll(&note, streams.NewDocument(mapof.Any{"type": "Note", "content": "hi"}))
	require.Nil(t, note.Poll)
}

// TestNullHiddenPollCounts: a hidden option count goes out as null through every JSON writer, and a
// real count (even one ending in 1) is untouched
func TestNullHiddenPollCounts(t *testing.T) {

	poll := object.Poll{
		ID:          "1",
		VotesCount:  4,
		VotersCount: 4,
		Options: []object.PollOption{
			{Title: "a", VotesCount: model.PollHiddenCount},
			{Title: "b", VotesCount: 11},
		},
	}

	encoded, err := marshalJSON(object.Status{ID: "1", Poll: &poll}, "", nil)
	require.NoError(t, err)
	require.Contains(t, string(encoded), `{"title":"a","votes_count":null}`)
	require.Contains(t, string(encoded), `{"title":"b","votes_count":11}`)
	require.Contains(t, string(encoded), `"votes_count":4`)
	require.NotContains(t, string(encoded), `-1`)

	// echo's serializer on an API route, indented and not
	for _, indent := range []string{"", "  "} {
		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/polls/1", nil), recorder)
		ctx.SetPath("/api/v1/polls/:id")
		require.NoError(t, JSONSerializer{}.Serialize(ctx, poll, indent))
		require.NotContains(t, recorder.Body.String(), "-1")
		require.Contains(t, recorder.Body.String(), "null")
	}

	// Any other route is encoded as echo encodes it, untouched
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/@me/whatever", nil), recorder)
	ctx.SetPath("/@me/:action")
	require.NoError(t, JSONSerializer{}.Serialize(ctx, poll, ""))
	require.Contains(t, recorder.Body.String(), `"votes_count":-1`)
}

// TestNullHiddenPollCounts_OnlyTheSentinel never rewrites a number that merely starts with -1
func TestNullHiddenPollCounts_OnlyTheSentinel(t *testing.T) {

	for _, body := range []string{
		`{"votes_count":-1.5}`,
		`{"votes_count":-12}`,
		`{"votes_count":-1e3}`,
		`{"other":-1}`,
	} {
		require.Equal(t, body, string(NullHiddenPollCounts([]byte(body))), body)
	}

	require.Equal(t, `[{"votes_count":null},{"votes_count": null}]`, string(NullHiddenPollCounts([]byte(`[{"votes_count":-1},{"votes_count": -1}]`))))
	require.Equal(t, `{"votes_count":null,"title":"a"}`, string(NullHiddenPollCounts([]byte(`{"votes_count":-1,"title":"a"}`))))
}
