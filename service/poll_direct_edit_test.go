package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	mockdb "github.com/benpate/data-mock"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// directPollProperties are the only properties a tally may write into a direct message's Question
var directPollProperties = []string{vocab.PropertyOneOf, vocab.PropertyAnyOf, model.PropertyVotersCount, vocab.PropertyEndTime, vocab.PropertyClosed}

// TestDirectQuestionTallyEdit_NamesOnlyPollFields confirms a tally writes the poll's own properties and
// nothing an edit of the message's text, content warning, addressing, or tags writes
func TestDirectQuestionTallyEdit_NamesOnlyPollFields(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tally := model.PollTally{Counts: []int{2, 1}, Voters: 3}

	for name, poll := range map[string]model.StreamPoll{
		"open, single":   {Options: []string{"Tacos", "Pho"}, EndDate: now.Unix() + 3600},
		"open, multiple": {Options: []string{"Tacos", "Pho"}, Multiple: true, EndDate: now.Unix() + 3600},
		"closed":         {Options: []string{"Tacos", "Pho"}, EndDate: now.Unix() - 60},
	} {
		edit := DirectQuestionTallyEdit(poll, tally, now)

		require.NotEmpty(t, edit.Set, name)

		for key := range edit.Set {
			require.Contains(t, directPollProperties, key, name)
		}

		for _, key := range edit.Unset {
			require.Contains(t, []string{vocab.PropertyOneOf, vocab.PropertyAnyOf}, key, name)
		}

		// Nothing a text edit writes, and nothing that decides who receives the message
		textEdit := NewDirectNoteEdit("<p>edited</p>", "cw", now)

		for key := range textEdit.Set {
			require.NotContains(t, edit.Set, key, name)
			require.NotContains(t, edit.Unset, key, name)
		}

		for _, key := range textEdit.Unset {
			require.NotContains(t, edit.Set, key, name)
			require.NotContains(t, edit.Unset, key, name)
		}

		for _, key := range []string{vocab.PropertyTo, vocab.PropertyCC, vocab.PropertyTag, vocab.PropertyID, vocab.PropertyAttributedTo, vocab.PropertyType, model.PropertyPollHideTotals} {
			require.NotContains(t, edit.Set, key, name)
			require.NotContains(t, edit.Unset, key, name)
		}
	}

	// `closed` is never removed, so a tally cannot undo the close claim
	open := DirectQuestionTallyEdit(model.StreamPoll{Options: []string{"Tacos", "Pho"}, EndDate: now.Unix() + 3600}, tally, now)
	require.NotContains(t, open.Unset, vocab.PropertyClosed)
	require.NotContains(t, open.Set, vocab.PropertyClosed)
}

// TestObject_EditValue_TallyWritesOnlyPollFields confirms the tally reaches the database as one
// conditional update naming only poll properties, scoped to the message's author, and that the Object
// in memory then holds the value as stored, including a text edit another server made meanwhile
func TestObject_EditValue_TallyWritesOnlyPollFields(t *testing.T) {

	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	now := time.Now()
	poll := model.StreamPoll{Options: []string{"Tacos", "Pho"}, EndDate: now.Unix() + 3600}

	question := model.NewObject()
	question.UserID = primitive.NewObjectID()
	question.Value = DirectQuestion(mapof.Any{"type": "Note", "content": "<p>old</p>", "to": []any{"https://remote.example/@bob"}}, poll, now)

	// The database answers with the text another server edited after this copy was loaded
	calls := make([]editCall, 0)
	objectService := Object{
		editValue: func(_ context.Context, _ data.Collection, userID primitive.ObjectID, objectID primitive.ObjectID, set mapof.Any, unset []string, _ int64) (mapof.Any, bool, error) {
			calls = append(calls, editCall{userID: userID, objectID: objectID, set: set, unset: unset})
			stored := mapof.Any{"type": "Question", "content": "<p>edited elsewhere</p>", "to": []any{"https://remote.example/@bob"}}
			for key, value := range set {
				stored[key] = value
			}
			return stored, true, nil
		},
	}

	require.NoError(t, objectService.EditValue(session, &question, DirectQuestionTallyEdit(poll, model.PollTally{Counts: []int{2, 1}, Voters: 3}, now)))

	require.Len(t, calls, 1)
	require.Equal(t, question.UserID, calls[0].userID)

	for key := range calls[0].set {
		require.Contains(t, directPollProperties, key)
	}

	require.Equal(t, "<p>edited elsewhere</p>", question.Value["content"], "the Update is built from the stored value")
	require.Equal(t, 3, question.Value[model.PropertyVotersCount])
}

// newReplicaSetObject stores a direct message's Question and returns two copies of it, as two servers
// would each have loaded it, and an Object service writing through the real conditional update
func newReplicaSetObject(t *testing.T, session data.Session, poll model.StreamPoll, now time.Time) (*Object, model.Object, model.Object) {

	t.Helper()

	objectService := &Object{editValue: queries.ObjectEditValue}

	question := model.NewObject()
	question.UserID = primitive.NewObjectID()
	question.Value = DirectQuestion(mapof.Any{
		"type":    "Note",
		"content": "<p>Lunch?</p>",
		"to":      []any{"https://remote.example/@bob"},
		"tag":     []any{mapof.Any{"type": "Mention", "href": "https://remote.example/@bob"}},
	}, poll, now)

	require.NoError(t, objectService.collection(session).Save(&question, "Created"))

	first := model.NewObject()
	require.NoError(t, objectService.LoadByID(session, question.UserID, question.ObjectID, &first))

	second := model.NewObject()
	require.NoError(t, objectService.LoadByID(session, question.UserID, question.ObjectID, &second))

	return objectService, first, second
}

// requireEditAndTally confirms the stored Question holds both the edited text and the tally
func requireEditAndTally(t *testing.T, objectService *Object, session data.Session, question model.Object) {

	t.Helper()

	stored := model.NewObject()
	require.NoError(t, objectService.LoadByID(session, question.UserID, question.ObjectID, &stored))

	require.Equal(t, "<p>Burritos?</p>", stored.Value.GetString(vocab.PropertyContent), "the edit survives")
	require.Equal(t, "cw", stored.Value.GetString(vocab.PropertySummary))
	require.EqualValues(t, 3, stored.Value.GetInt(model.PropertyVotersCount), "the tally survives")
	require.Equal(t, []string{"https://remote.example/@bob"}, []string(stored.Value.GetSliceOfString(vocab.PropertyTo)), "the audience never changes")
}

// TestDirectPoll_EditThenTally is an edit of a poll message on one server, then a tally written on
// another from a copy loaded before the edit: the tally must not undo the edit
func TestDirectPoll_EditThenTally(t *testing.T) {

	_, session := newReplicaSetSession(t)

	now := time.Now()
	poll := model.StreamPoll{Options: []string{"Tacos", "Pho"}, EndDate: now.Unix() + 3600}
	objectService, editor, tallier := newReplicaSetObject(t, session, poll, now)

	require.NoError(t, objectService.EditValue(session, &editor, NewDirectNoteEdit("<p>Burritos?</p>", "cw", now)))
	require.NoError(t, objectService.EditValue(session, &tallier, DirectQuestionTallyEdit(poll, model.PollTally{Counts: []int{2, 1}, Voters: 3}, now)))

	requireEditAndTally(t, objectService, session, editor)
	require.Equal(t, "<p>Burritos?</p>", tallier.Value.GetString(vocab.PropertyContent), "the tally's Update carries the edited text")
}

// TestDirectPoll_TallyThenEdit is a tally on one server, then an edit written on another from a copy
// loaded before the tally: the edit must not undo the tally
func TestDirectPoll_TallyThenEdit(t *testing.T) {

	_, session := newReplicaSetSession(t)

	now := time.Now()
	poll := model.StreamPoll{Options: []string{"Tacos", "Pho"}, EndDate: now.Unix() + 3600}
	objectService, editor, tallier := newReplicaSetObject(t, session, poll, now)

	require.NoError(t, objectService.EditValue(session, &tallier, DirectQuestionTallyEdit(poll, model.PollTally{Counts: []int{2, 1}, Voters: 3}, now)))
	require.NoError(t, objectService.EditValue(session, &editor, NewDirectNoteEdit("<p>Burritos?</p>", "cw", now)))

	requireEditAndTally(t, objectService, session, editor)
	require.EqualValues(t, 3, editor.Value.GetInt(model.PropertyVotersCount), "the edit's Update carries the tally")
}
