package service

import (
	"context"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	mockdb "github.com/benpate/data-mock"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const (
	testSelf  = "https://example.com/@me"
	testAlice = "https://a.example/@alice"
	testBob   = "https://b.example/@bob"
	testCarol = "https://c.example/@carol"
)

// TestConversationKey_OnePersonOrGroup confirms one other person keys the conversation by their address, and
// a group by a digest that does not depend on order or repeats
func TestConversationKey_OnePersonOrGroup(t *testing.T) {

	require.Equal(t, "", ConversationKey(nil))
	require.Equal(t, "", ConversationKey([]string{"", ""}))
	require.Equal(t, testAlice, ConversationKey([]string{testAlice, testAlice}))

	group := ConversationKey([]string{testAlice, testBob})
	require.True(t, strings.HasPrefix(group, ConversationGroupPrefix))
	require.Equal(t, group, ConversationKey([]string{testBob, testAlice, testBob}))
	require.NotEqual(t, group, ConversationKey([]string{testAlice, testBob, testCarol}))
	require.NotEqual(t, group, ConversationKey([]string{testAlice}))
}

// TestConversationID_RoundTrip confirms one-person IDs match the Mastodon API's, and groups round trip too
func TestConversationID_RoundTrip(t *testing.T) {

	one := ConversationIDFromKey(testAlice)
	require.Equal(t, EncodeConversationID(testAlice), one)

	key, ok := ConversationKeyFromID(one)
	require.True(t, ok)
	require.Equal(t, testAlice, key)

	group := ConversationKey([]string{testAlice, testBob})
	key, ok = ConversationKeyFromID(ConversationIDFromKey(group))
	require.True(t, ok)
	require.Equal(t, group, key)
}

// TestConversationKeyFromID_Malformed confirms nothing but a web address or a group digest is accepted
func TestConversationKeyFromID_Malformed(t *testing.T) {

	for _, id := range []string{
		"",
		"c_",
		"c_***",
		"x_" + "aHR0cHM6Ly9hLmV4YW1wbGUvQGFsaWNl",
		EncodeConversationID("not a url"),
		EncodeConversationID("javascript:alert(1)"),
		EncodeConversationID("ftp://a.example/@alice"),
		"g_",
		"g_short",
		"g_" + strings.Repeat("Z", groupKeyLength),
		"g_" + strings.Repeat("a", groupKeyLength+1),
		"g_" + strings.Repeat("A", groupKeyLength),
	} {
		_, ok := ConversationKeyFromID(id)
		require.False(t, ok, id)
	}
}

// TestSentConversationKey confirms a sent message is keyed by everyone but the sender, and a public or
// followers audience is not a conversation
func TestSentConversationKey(t *testing.T) {

	require.Equal(t, testAlice, SentConversationKey([]string{testAlice}, testSelf))
	require.Equal(t, testAlice, SentConversationKey([]string{testSelf, testAlice}, testSelf))
	require.Equal(t, ConversationKey([]string{testAlice, testBob}), SentConversationKey([]string{testBob, testAlice}, testSelf))
	require.Equal(t, "", SentConversationKey([]string{testSelf}, testSelf))
	require.Equal(t, "", SentConversationKey([]string{testAlice, vocab.NamespaceActivityStreamsPublic}, testSelf))
	require.Equal(t, "", SentConversationKey([]string{testAlice, "https://example.com/@me/pub/followers"}, testSelf))
}

// TestReceivedConversationKey confirms a message addressed to others as well as the User is a group
func TestReceivedConversationKey(t *testing.T) {

	alone := model.Notification{Actor: model.PersonLink{ProfileURL: testAlice}}
	require.Equal(t, testAlice, ReceivedConversationKey(alone))

	group := model.Notification{Actor: model.PersonLink{ProfileURL: testAlice}, Participants: []string{testBob}}
	require.Equal(t, ConversationKey([]string{testAlice, testBob}), ReceivedConversationKey(group))

	// A sender's reply in the same group, from the other side, is the same conversation
	reverse := model.Notification{Actor: model.PersonLink{ProfileURL: testBob}, Participants: []string{testAlice}}
	require.Equal(t, ReceivedConversationKey(group), ReceivedConversationKey(reverse))
}

// TestGroupConversationsBy_Unread confirms a conversation is unread if any message in it is, and the
// newest message stands for it
func TestGroupConversationsBy_Unread(t *testing.T) {

	read := func(created int64, actor string, participants ...string) model.Notification {
		n := model.NewNotification()
		n.CreateDate = created
		n.ReadDate = 1
		n.Actor.ProfileURL = actor
		n.Participants = participants
		return n
	}

	unread := read(1, testAlice)
	unread.ReadDate = model.NewNotification().ReadDate

	groups := GroupConversationsBy([]model.Notification{read(5, testAlice), read(4, testAlice, testBob), unread}, 10, ReceivedConversationKey)
	require.Len(t, groups, 2, "one for Alice alone, one for the group")
	require.Equal(t, int64(5), groups[0].Latest.CreateDate)
	require.True(t, groups[0].Unread)
	require.False(t, groups[1].Unread)
}

// TestDirectParticipants confirms a message's other recipients are kept, without the User, the sender,
// public or followers addresses, repeats, or more than the cap
func TestDirectParticipants(t *testing.T) {

	user := &model.User{ProfileURL: testSelf}

	message := streams.NewDocument(mapof.Any{
		vocab.PropertyTo: []any{testSelf, testBob, vocab.NamespaceActivityStreamsPublic, testBob},
		vocab.PropertyCC: []any{testAlice, testCarol, "https://a.example/@alice/followers"},
	})

	require.Equal(t, []string{testBob, testCarol}, directParticipants(message, user, testAlice))
	require.Empty(t, directParticipants(streams.NewDocument(mapof.Any{vocab.PropertyTo: []any{testSelf}}), user, testAlice))

	many := make([]any, 0)

	for index := 0; index < maxDirectParticipants+20; index++ {
		many = append(many, "https://m.example/@u"+primitive.NewObjectID().Hex())
	}

	require.Len(t, directParticipants(streams.NewDocument(mapof.Any{vocab.PropertyTo: many}), user, testAlice), maxDirectParticipants)
}

// TestTemplate_LoadByRole confirms a Template with the role is found, one whose ID is the role wins, and
// the choice does not depend on map order
func TestTemplate_LoadByRole(t *testing.T) {

	build := func(id string, role string, modelName string) model.Template {
		template := model.NewTemplate(id, nil)
		template.TemplateRole = role
		template.Model = modelName
		return template
	}

	service := Template{templates: map[string]model.Template{
		"qwerty-conversations": build("qwerty-conversations", "user-conversations", "Conversations"),
		"another-conversation": build("another-conversation", "user-conversations", "Conversations"),
		"wrong-model":          build("aaa", "user-conversations", "Stream"),
		"other-role":           build("other-role", "user-notifications", "Conversations"),
	}}

	for range 20 {
		found, err := service.LoadByRole("user-conversations", "Conversations")
		require.NoError(t, err)
		require.Equal(t, "another-conversation", found.TemplateID)
	}

	service.templates["user-conversations"] = build("user-conversations", "user-conversations", "Conversations")
	found, err := service.LoadByRole("user-conversations", "Conversations")
	require.NoError(t, err)
	require.Equal(t, "user-conversations", found.TemplateID, "an app's own template wins")

	_, err = service.LoadByRole("user-settings", "User")
	require.Error(t, err)

	// A Template whose ID is the role, but that builds another model, does not win
	service.templates["user-conversations"] = build("user-conversations", "user-conversations", "Stream")
	found, err = service.LoadByRole("user-conversations", "Conversations")
	require.NoError(t, err)
	require.Equal(t, "another-conversation", found.TemplateID)
}

// TestNotification_SaveKeepsParticipants confirms a direct message's other recipients pass the schema and come back
func TestNotification_SaveKeepsParticipants(t *testing.T) {

	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	notificationService := NewNotification()
	notification := model.NewNotification()
	notification.UserID = primitive.NewObjectID()
	notification.Type = model.NotificationTypeDirect
	notification.Participants = []string{testBob, testCarol}

	require.NoError(t, notificationService.Save(session, &notification, "test"))

	loaded := model.NewNotification()
	require.NoError(t, session.Collection("Notification").Load(exp.Equal("_id", notification.NotificationID), &loaded))
	require.Equal(t, []string{testBob, testCarol}, []string(loaded.Participants))

	value, ok := loaded.GetPointer("participants")
	require.True(t, ok)
	require.NotNil(t, value)
}
