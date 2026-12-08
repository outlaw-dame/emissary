package service

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	mockdb "github.com/benpate/data-mock"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// editCall records what EditAddressed asked the database to write
type editCall struct {
	userID   primitive.ObjectID
	objectID primitive.ObjectID
	set      mapof.Any
	unset    []string
}

// fakeEditValue stands in for queries.ObjectEditValue, which needs a real MongoDB, and answers `matched`
func fakeEditValue(calls *[]editCall, matched bool) func(context.Context, data.Collection, primitive.ObjectID, primitive.ObjectID, mapof.Any, []string, int64) (mapof.Any, bool, error) {
	return func(_ context.Context, _ data.Collection, userID primitive.ObjectID, objectID primitive.ObjectID, set mapof.Any, unset []string, _ int64) (mapof.Any, bool, error) {
		*calls = append(*calls, editCall{userID: userID, objectID: objectID, set: set, unset: unset})
		return nil, matched, nil
	}
}

// sendTestDirectMessage creates a direct message from userID through CreateAddressed and returns its stored Object
func sendTestDirectMessage(t *testing.T, objectService *Object, session data.Session, userID primitive.ObjectID, to ...any) model.Object {

	activity := newTestNoteActivity(userID, to...)

	note := activity.Object().Map()
	note[vocab.PropertySummary] = "old warning"
	note[propertySensitive] = true
	note[vocab.PropertyTag] = []any{mapof.Any{"type": "Mention", "href": "https://remote.example/@bob", "name": "@bob"}}
	activity.SetProperty(vocab.PropertyObject, note)

	_, _, err := objectService.CreateAddressed(session, userID, activity)
	require.NoError(t, err)

	object := model.NewObject()
	require.NoError(t, session.Collection("Object").Load(exp.Equal("userId", userID), &object))
	return object
}

// TestNewDirectNoteEdit_ContentWarning confirms spoiler text becomes Mastodon's content warning, and
// an edit without one removes it
func TestNewDirectNoteEdit_ContentWarning(t *testing.T) {

	now := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)

	edit := NewDirectNoteEdit("<p>hi</p>", "spoilers", now)
	require.Equal(t, "<p>hi</p>", edit.Set[vocab.PropertyContent])
	require.Equal(t, "2026-12-02T10:00:00Z", edit.Set[vocab.PropertyUpdated])
	require.Equal(t, "spoilers", edit.Set[vocab.PropertySummary])
	require.Equal(t, true, edit.Set[propertySensitive])
	require.Empty(t, edit.Unset)

	edit = NewDirectNoteEdit("<p>hi</p>", "", now)
	require.NotContains(t, edit.Set, vocab.PropertySummary)
	require.ElementsMatch(t, []string{vocab.PropertySummary, propertySensitive}, edit.Unset)
}

// TestNewDirectNoteEdit_NeverTouchesAddressing confirms an edit never names the message's audience,
// tags, or poll, so the conditional update cannot change who receives it
func TestNewDirectNoteEdit_NeverTouchesAddressing(t *testing.T) {

	edit := NewDirectNoteEdit("<p>hi</p>", "cw", time.Now())

	for _, property := range []string{vocab.PropertyTo, vocab.PropertyCC, vocab.PropertyBTo, vocab.PropertyBCC, vocab.PropertyTag, vocab.PropertyID, vocab.PropertyAttributedTo, vocab.PropertyOneOf, vocab.PropertyAnyOf, vocab.PropertyClosed, vocab.PropertyPublished} {
		require.NotContains(t, edit.Set, property)
		require.NotContains(t, edit.Unset, property)
	}
}

// TestObjectEdit_Apply confirms the in-memory value matches what the update writes
func TestObjectEdit_Apply(t *testing.T) {

	value := mapof.Any{"content": "old", "summary": "cw", "sensitive": true, "to": []any{"https://remote.example/@bob"}}
	NewDirectNoteEdit("new", "", time.Now()).Apply(value)

	require.Equal(t, "new", value["content"])
	require.NotContains(t, value, "summary")
	require.NotContains(t, value, "sensitive")
	require.Contains(t, value, "updated")
	require.Equal(t, []any{"https://remote.example/@bob"}, value["to"])
}

// TestDirectUpdate_AddressedToParticipants confirms the Update goes to the message's own to and cc,
// from its author, and never to Public
func TestDirectUpdate_AddressedToParticipants(t *testing.T) {

	value := mapof.Any{
		"type":         "Note",
		"id":           "https://example.com/@me/pub/objects/1",
		"attributedTo": "https://example.com/@me",
		"to":           []any{"https://remote.example/@bob"},
		"cc":           []any{"https://other.example/@carol"},
	}

	update := DirectUpdate(value)
	require.Equal(t, vocab.ActivityTypeUpdate, update.Type())
	require.Equal(t, "https://example.com/@me", update.ActorID())
	require.False(t, update.IsPublic())
	require.ElementsMatch(t, []string{"https://remote.example/@bob", "https://other.example/@carol"}, update.Recipients())
	require.Equal(t, "https://example.com/@me/pub/objects/1", update.Object().ID())
}

// TestObject_EditAddressed confirms an edit is written with one conditional update for the author,
// and its Update is put into the author's outbox, addressed to the message's recipients alone
func TestObject_EditAddressed(t *testing.T) {

	objectService, _ := newTestObjectServices()
	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	userID := primitive.NewObjectID()
	message := sendTestDirectMessage(t, objectService, session, userID, "https://remote.example/@bob")
	objectURL := message.Value.GetString(vocab.PropertyID)

	calls := make([]editCall, 0)
	objectService.editValue = fakeEditValue(&calls, true)

	activityURL, err := objectService.EditAddressed(session, &message, NewDirectNoteEdit("<p>edited</p>", "", time.Now()))
	require.NoError(t, err)

	// One write, scoped to the author and this Object
	require.Len(t, calls, 1)
	require.Equal(t, userID, calls[0].userID)
	require.Equal(t, message.ObjectID, calls[0].objectID)
	require.Equal(t, "<p>edited</p>", calls[0].set[vocab.PropertyContent])

	// The Object in memory matches, with its addressing and tags untouched
	require.Equal(t, "<p>edited</p>", message.Value[vocab.PropertyContent])
	require.NotContains(t, message.Value, vocab.PropertySummary)
	require.Equal(t, objectURL, message.Value[vocab.PropertyID])
	require.Contains(t, message.Value, vocab.PropertyTag)

	// The Update is in the outbox, to the recipient alone
	item := model.NewOutboxItem()
	require.NoError(t, session.Collection("Outbox2").Load(exp.Equal("url", activityURL), &item))

	update := streams.NewDocument(item.Activity)
	require.Equal(t, vocab.ActivityTypeUpdate, update.Type())
	require.Equal(t, "https://example.com/@"+userID.Hex(), update.ActorID())
	require.False(t, update.IsPublic())
	require.Equal(t, []string{"https://remote.example/@bob"}, []string(item.Recipients))
	require.Equal(t, objectURL, update.Object().ID())
	require.Equal(t, "<p>edited</p>", update.Object().Content())
	require.NotEmpty(t, update.Object().Get(vocab.PropertyUpdated).String())
}

// TestObject_EditAddressed_NotMatched confirms a message deleted or taken meanwhile is not found, and
// no Update is sent
func TestObject_EditAddressed_NotMatched(t *testing.T) {

	objectService, _ := newTestObjectServices()
	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	userID := primitive.NewObjectID()
	message := sendTestDirectMessage(t, objectService, session, userID, "https://remote.example/@bob")

	calls := make([]editCall, 0)
	objectService.editValue = fakeEditValue(&calls, false)

	_, err = objectService.EditAddressed(session, &message, NewDirectNoteEdit("<p>edited</p>", "", time.Now()))
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))

	// Only the message's own Create is in the outbox
	count, err := session.Collection("Outbox2").Count(exp.All())
	require.NoError(t, err)
	require.Equal(t, int64(1), count, "an edit that changed nothing must send nothing")
}

// TestObject_EditAddressed_RefusesPublic confirms a public object is never edited or sent from here
func TestObject_EditAddressed_RefusesPublic(t *testing.T) {

	objectService, _ := newTestObjectServices()
	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	calls := make([]editCall, 0)
	objectService.editValue = fakeEditValue(&calls, true)

	message := model.NewObject()
	message.UserID = primitive.NewObjectID()
	message.Value = mapof.Any{"type": "Note", "to": []any{vocab.NamespaceActivityStreamsPublic}}

	_, err = objectService.EditAddressed(session, &message, NewDirectNoteEdit("<p>edited</p>", "", time.Now()))
	require.Error(t, err)
	require.Empty(t, calls, "nothing is written for a public object")
}

// TestObject_EditAddressed_RefusesFollowers confirms a stored message that was tampered to name a
// followers collection is never edited or sent, in either of its address lists
func TestObject_EditAddressed_RefusesFollowers(t *testing.T) {

	for _, property := range []string{"to", "cc"} {
		t.Run(property, func(t *testing.T) {

			objectService, _ := newTestObjectServices()
			session, err := mockdb.New().Session(context.Background())
			require.NoError(t, err)

			calls := make([]editCall, 0)
			objectService.editValue = fakeEditValue(&calls, true)

			message := model.NewObject()
			message.UserID = primitive.NewObjectID()
			message.Value = mapof.Any{
				"type":    "Note",
				"to":      []any{"https://remote.example/@bob"},
				property:  []any{"https://example.com/@me/pub/followers"},
				"content": "<p>old</p>",
			}

			_, err = objectService.EditAddressed(session, &message, NewDirectNoteEdit("<p>edited</p>", "", time.Now()))
			require.Error(t, err)
			require.Equal(t, http.StatusBadRequest, derp.ErrorCode(err))
			require.Empty(t, calls, "nothing is written")
		})
	}
}

// TestObject_LoadOwnedByURL_OnlyTheAuthor confirms a message is never reached through someone
// else's account, or through another server's address
func TestObject_LoadOwnedByURL_OnlyTheAuthor(t *testing.T) {

	objectService, _ := newTestObjectServices()
	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	author := primitive.NewObjectID()
	objectURL := objectService.ActivityPubURL(author, primitive.NewObjectID())
	result := model.NewObject()

	err = objectService.LoadOwnedByURL(session, primitive.NewObjectID(), objectURL, &result)
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err), "another User")

	err = objectService.LoadOwnedByURL(session, primitive.NilObjectID, objectURL, &result)
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err), "an anonymous caller")

	err = objectService.LoadOwnedByURL(session, author, "https://remote.example/@"+author.Hex()+"/pub/objects/"+primitive.NewObjectID().Hex(), &result)
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err), "another server")
}

// TestNotify_DirectMessageUpdateIsQuiet: an edited direct message is sent to its participants as an
// Update, and must not notify them of a new message
func TestNotify_DirectMessageUpdateIsQuiet(t *testing.T) {

	user := model.NewUser()
	user.ProfileURL = "https://local.example/@bob"

	activity := streams.NewDocument(mapof.Any{
		"type":  "Update",
		"actor": "https://remote.example/users/alice",
		"to":    []any{user.ProfileURL},
		"object": mapof.Any{
			"type":    "Note",
			"to":      []any{user.ProfileURL},
			"content": "<p>edited</p>",
		},
	})

	// A zero service would panic on any database call, so returning nil proves nothing was written
	notificationService := NewNotification()
	require.NoError(t, notificationService.notifyFromCreateOrUpdate(nil, &user, activity))
}

// TestIsFollowersAddress pins which addresses are audiences: a followers collection is, but a person
// who happens to be named "followers" is not
func TestIsFollowersAddress(t *testing.T) {

	for address, expected := range map[string]bool{
		"https://example.com/@me/pub/followers":              true,
		"https://mastodon.example/users/alice/followers":     true,
		"https://mastodon.example/users/alice/followers/":    true,
		"https://mastodon.example/users/followers/followers": true,
		"https://mastodon.example/users/users/followers":     true,
		"https://mastodon.example/users/ap/followers":        true,
		"https://mastodon.example/users/u/followers":         true,
		"https://example.com/accounts/actors/followers":      true,
		"https://mastodon.example/users/followers":           false,
		"https://mastodon.example/@followers":                false,
		"https://example.com/actors/followers":               false,
		"https://example.com/users/alice":                    false,
		"%zz":                                                false,
	} {
		require.Equal(t, expected, isFollowersAddress(address), address)
	}
}

// TestSentConversationKey_PersonNamedFollowers confirms a person whose profile ends in "/followers"
// still counts as someone in the conversation
func TestSentConversationKey_PersonNamedFollowers(t *testing.T) {

	person := "https://mastodon.example/users/followers"
	require.Equal(t, ConversationKey([]string{person}), SentConversationKey([]string{person, "https://example.com/@me"}, "https://example.com/@me"))
	require.Empty(t, SentConversationKey([]string{"https://mastodon.example/users/alice/followers"}, "https://example.com/@me"))
}
