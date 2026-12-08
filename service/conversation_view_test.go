package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	mockdb "github.com/benpate/data-mock"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/compare"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// conversationFixture is a Conversation service on an in-memory database, with two Users
type conversationFixture struct {
	service *Conversation
	object  *Object
	session data.Session
	alice   *model.User // the signed-in User in most tests
	mallory *model.User // another User on the same server
	remote  map[string]streams.Document
	votes   []string // the questions voted on
	edits   []editCall
	marks   [][]primitive.ObjectID // the ID list of each batch update the service asked for
	logged  []primitive.ObjectID   // the User behind each ConversationLog entry the service asked for
}

func newConversationFixture(t *testing.T) *conversationFixture {

	objectService, _ := newTestObjectServices()
	session, err := mockdb.New().Session(context.Background())
	require.NoError(t, err)

	notificationService := NewNotification()
	fixture := &conversationFixture{
		object:  objectService,
		session: session,
		alice:   newConversationUser("Alice"),
		mallory: newConversationUser("Mallory"),
		remote:  map[string]streams.Document{},
	}

	objectService.editValue = fakeEditValue(&fixture.edits, true)

	fixture.service = &Conversation{
		contentService:      &Content{},
		notificationService: &notificationService,
		objectService:       objectService,
		groupChecks:         newGroupChecks(),
		queryNotifications: func(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error) {
			return queryTestNotifications(session, userID, criteria, options...)
		},
		loadObject: func(session data.Session, userID primitive.ObjectID, objectID primitive.ObjectID, result *model.Object) error {
			return loadTestObject(session, userID, objectID, result)
		},
		querySent: queryTestSent,
		loadRemote: func(_ primitive.ObjectID, address string, _ bool) (streams.Document, error) {
			if document, ok := fixture.remote[address]; ok {
				return document, nil
			}
			return streams.NilDocument(), errors.New("unreachable")
		},
		ownVotes: func(data.Session, primitive.ObjectID, []string) map[string]model.PollVote {
			return map[string]model.PollVote{}
		},
		castVote: func(_ data.Session, _ *model.User, question streams.Document, _ []int) error {
			fixture.votes = append(fixture.votes, question.ID())
			return nil
		},
		appendLog: func(_ data.Session, userID primitive.ObjectID) {
			fixture.logged = append(fixture.logged, userID)
		},
		// Stands in for Notification.MarkRead, which needs MongoDB.  It keeps the same rule: only the User's own unread rows.
		markRead: func(session data.Session, userID primitive.ObjectID, ids []primitive.ObjectID, readDate int64) error {
			fixture.marks = append(fixture.marks, ids)
			for _, id := range ids {
				notification := model.NewNotification()
				if err := session.Collection("Notification").Load(exp.Equal("_id", id), &notification); err != nil {
					continue
				}
				if notification.UserID == userID && notification.NotRead() {
					notification.ReadDate = readDate
					if err := session.Collection("Notification").Save(&notification, "test"); err != nil {
						return err
					}
				}
			}
			return nil
		},
	}

	return fixture
}

func newConversationUser(name string) *model.User {
	user := model.NewUser()
	user.UserID = primitive.NewObjectID()
	user.DisplayName = name
	user.Username = strings.ToLower(name)
	user.ProfileURL = "https://example.com/@" + user.UserID.Hex()
	return &user
}

// receive stores a direct message that someone sent to the User, as the inbox does, and the remote copy it points at
func (fixture *conversationFixture) receive(t *testing.T, user *model.User, from string, name string, created int64, content string, others ...string) model.Notification {

	n := model.NewNotification()
	n.UserID = user.UserID
	n.Type = model.NotificationTypeDirect
	n.Subtype = model.NotificationSubtypePlaintext
	n.Actor = model.PersonLink{ProfileURL: from, Name: name, Username: "@x@y.example"}
	n.ObjectURL = from + "/notes/" + primitive.NewObjectID().Hex()
	n.ObjectSummary = plainText(content)
	n.Participants = others
	require.NoError(t, fixture.session.Collection("Notification").Save(&n, "test"))

	// The database stamps a new record with the time it was saved, and the stored record is this one
	n.CreateDate = created

	fixture.remote[n.ObjectURL] = streams.NewDocument(mapof.Any{
		vocab.PropertyID:        n.ObjectURL,
		vocab.PropertyType:      vocab.ObjectTypeNote,
		vocab.PropertyContent:   content,
		vocab.PropertyPublished: time.UnixMilli(created).UTC().Format(time.RFC3339),
	})

	return n
}

// send stores a direct message that the User sent, as Create does
func (fixture *conversationFixture) send(t *testing.T, user *model.User, created int64, content string, to ...string) model.Object {

	object := model.NewObject()
	object.UserID = user.UserID
	object.Permissions = to
	object.Value = mapof.Any{
		vocab.PropertyID:           fixture.object.ActivityPubURL(user.UserID, object.ObjectID),
		vocab.PropertyType:         vocab.ObjectTypeNote,
		vocab.PropertyAttributedTo: user.ProfileURL,
		vocab.PropertyContent:      content,
		vocab.PropertyTo:           anyList(to),
		vocab.PropertyTag:          []any{mapof.Any{"type": "Mention", "href": to[0], "name": "@x@y.example"}},
	}

	require.NoError(t, fixture.session.Collection("Object").Save(&object, "test"))

	// The database stamps a new record with the time it was saved, and the stored record is this one
	object.CreateDate = created
	return object
}

func anyList(values []string) []any {
	result := make([]any, 0, len(values))
	for _, value := range values {
		result = append(result, value)
	}
	return result
}

// TestConversation_ThreadsOrderUnreadAndGroups lists one thread per person or group, newest first, with
// the User's own messages counted
func TestConversation_ThreadsOrderUnreadAndGroups(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.receive(t, fixture.alice, testAlice, "Ann", 1000, "<p>old from ann</p>")
	fixture.receive(t, fixture.alice, testBob, "Bo", 3000, "<p>newest from bo</p>")
	fixture.receive(t, fixture.alice, testAlice, "Ann", 2000, "<p>newer from ann</p>")
	fixture.receive(t, fixture.alice, testCarol, "Cy", 2500, "<p>to the group</p>", testBob)
	fixture.send(t, fixture.alice, 4000, "<p>my reply to carol and bo</p>", testCarol, testBob)

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.Len(t, threads, 3)

	// The group is newest because the User's own reply is its newest message
	require.True(t, threads[0].IsGroup)
	require.True(t, threads[0].LatestMine)
	require.Equal(t, "my reply to carol and bo", threads[0].Snippet)
	require.Len(t, threads[0].Participants, 2)

	require.Equal(t, "Bo", threads[1].Title)
	require.False(t, threads[1].IsGroup)
	require.Equal(t, "newest from bo", threads[1].Snippet)
	require.True(t, time.UnixMilli(3000).Equal(threads[1].Created))
	require.True(t, threads[1].Unread)

	require.Equal(t, "Ann", threads[2].Title)
	require.Equal(t, "newer from ann", threads[2].Snippet)
	require.Equal(t, EncodeConversationID(testAlice), threads[2].ID, "a one-person ID matches the Mastodon API's")
}

// TestConversation_ThreadsPageSize bounds the list
func TestConversation_ThreadsPageSize(t *testing.T) {

	fixture := newConversationFixture(t)

	for index := 0; index < 8; index++ {
		fixture.receive(t, fixture.alice, "https://r.example/@p"+primitive.NewObjectID().Hex(), "P", int64(1000+index), "<p>hi</p>")
	}

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 3)
	require.NoError(t, err)
	require.Len(t, threads, 3)

	threads, err = fixture.service.Threads(fixture.session, fixture.alice, 100000)
	require.NoError(t, err)
	require.Len(t, threads, 8, "an oversize request is capped, never larger than what exists")
	require.LessOrEqual(t, len(threads), ConversationThreadsPageSize)
}

// TestConversation_ThreadsOnlyTheUsersOwn confirms another User's messages never appear in the list
func TestConversation_ThreadsOnlyTheUsersOwn(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.receive(t, fixture.mallory, testBob, "Secret Bo", 1000, "<p>for mallory only</p>")
	fixture.send(t, fixture.mallory, 2000, "<p>mallory to bob</p>", testBob)
	fixture.receive(t, fixture.alice, testAlice, "Ann", 3000, "<p>for alice</p>")

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	require.Equal(t, "Ann", threads[0].Title)

	none, err := fixture.service.Threads(fixture.session, &model.User{}, 10)
	require.NoError(t, err)
	require.Empty(t, none)
}

// TestConversation_ThreadOldestFirst reads messages oldest to newest, both directions, with who wrote each
func TestConversation_ThreadOldestFirst(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.receive(t, fixture.alice, testBob, "Bo", 3000, "<p>third</p>")
	fixture.send(t, fixture.alice, 2000, "<p>second</p>", testBob)
	fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>first</p>")

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.False(t, view.IsEmpty())
	require.Len(t, view.Messages, 3)

	require.Equal(t, "<p>first</p>", string(view.Messages[0].HTML))
	require.False(t, view.Messages[0].Mine)
	require.Equal(t, "Bo", view.Messages[0].Author.Name)
	require.True(t, view.Messages[0].Unread)

	require.Equal(t, "<p>second</p>", string(view.Messages[1].HTML))
	require.True(t, view.Messages[1].Mine)
	require.Equal(t, "second", view.Messages[1].Text, "the edit form starts from the text as it was typed")
	require.Empty(t, view.Messages[0].Text, "and only for the User's own message")
	require.Equal(t, "Alice", view.Messages[1].Author.Name)
	require.True(t, strings.HasPrefix(view.Messages[0].Token, "r_"))
	require.False(t, strings.HasPrefix(view.Messages[1].Token, "r_"))

	require.Equal(t, "<p>third</p>", string(view.Messages[2].HTML))
	require.True(t, time.UnixMilli(3000).Equal(view.Created))
}

// TestConversation_ThreadMessageBound returns only the newest messages of a long thread
func TestConversation_ThreadMessageBound(t *testing.T) {

	fixture := newConversationFixture(t)

	for index := 0; index < ConversationMessagesPageSize+20; index++ {
		fixture.receive(t, fixture.alice, testBob, "Bo", int64(1000+index), fmt.Sprintf("<p>m%d</p>", index))
	}

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, ConversationMessagesPageSize)
	require.Equal(t, fmt.Sprintf("<p>m%d</p>", ConversationMessagesPageSize+19), string(view.Messages[len(view.Messages)-1].HTML), "the newest")
	require.Equal(t, "<p>m20</p>", string(view.Messages[0].HTML), "the oldest of the newest")
}

// TestConversation_ThreadNotFoundIsUniform confirms a thread of someone else's, a malformed ID, and one that
// does not exist all answer the same empty view with no error
func TestConversation_ThreadNotFoundIsUniform(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.receive(t, fixture.mallory, testBob, "Bo", 1000, "<p>mallory's private message</p>")
	fixture.send(t, fixture.mallory, 2000, "<p>mallory to bob and carol</p>", testBob, testCarol)

	groupID := ConversationIDFromKey(ConversationKey([]string{testBob, testCarol}))

	// The very same IDs work for Mallory...
	mine, err := fixture.service.Thread(fixture.session, fixture.mallory, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, mine.Messages, 1)

	group, err := fixture.service.Thread(fixture.session, fixture.mallory, groupID)
	require.NoError(t, err)
	require.Len(t, group.Messages, 1)

	// ...and are empty for Alice, exactly as a made-up or malformed one is
	for _, id := range []string{
		EncodeConversationID(testBob),
		groupID,
		EncodeConversationID("https://nobody.example/@nobody"),
		"g_" + strings.Repeat("0", groupKeyLength),
		"c_***",
		"",
		"../../etc/passwd",
	} {
		view, err := fixture.service.Thread(fixture.session, fixture.alice, id)
		require.NoError(t, err, id)
		require.True(t, view.IsEmpty(), id)
		require.Empty(t, view.Messages, id)
	}
}

// TestConversation_GroupThreadParticipants confirms a group thread knows its members from the messages,
// and the same people are one thread whoever started it
func TestConversation_GroupThreadParticipants(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>hi both</p>", testCarol)
	fixture.receive(t, fixture.alice, testCarol, "Cy", 2000, "<p>hi back</p>", testBob)
	fixture.send(t, fixture.alice, 3000, "<p>hello you two</p>", testBob, testCarol)
	fixture.receive(t, fixture.alice, testBob, "Bo", 4000, "<p>just me</p>")

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.Len(t, threads, 2)

	group := threads[1]
	require.True(t, group.IsGroup)

	view, err := fixture.service.Thread(fixture.session, fixture.alice, group.ID)
	require.NoError(t, err)
	require.True(t, view.IsGroup)
	require.Len(t, view.Messages, 3, "the message from Bo alone is another thread")

	addresses := []string{}

	for _, person := range view.Participants {
		addresses = append(addresses, person.ActorURL)
	}

	require.ElementsMatch(t, []string{testBob, testCarol}, addresses)
	require.NotContains(t, addresses, fixture.alice.ProfileURL)
}

// TestConversation_NeutralizesMarkup confirms scripts in a message, a name, and a content warning are not
// printed as markup
func TestConversation_NeutralizesMarkup(t *testing.T) {

	fixture := newConversationFixture(t)

	n := fixture.receive(t, fixture.alice, testBob, `<img src=x onerror=alert(1)>Bo`, 1000, `<p onclick="x()">hi<script>alert(1)</script><a href="javascript:alert(1)">link</a></p>`)
	fixture.remote[n.ObjectURL].Map()[vocab.PropertySummary] = `<b>warning</b><script>x</script>`

	fixture.send(t, fixture.alice, 2000, `<p>mine<script>alert(2)</script></p>`, testBob)

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, 2)

	for _, message := range view.Messages {
		body := string(message.HTML)
		require.NotContains(t, body, "<script")
		require.NotContains(t, body, "onclick")
		require.NotContains(t, body, "javascript:")
	}

	require.NotContains(t, view.Messages[0].Author.Name, "<")
	require.NotContains(t, view.Messages[0].SpoilerText, "<")
	require.Equal(t, "warning", strings.TrimSpace(strings.ReplaceAll(view.Messages[0].SpoilerText, "x", "")))
	require.NotContains(t, view.Participants[0].Name, "<")

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.NotContains(t, threads[0].Title, "<")
	require.NotContains(t, threads[0].Snippet, "<")
}

// TestConversation_AuthorMismatchFallsBackToSummary refuses to draw a fetched message under a sender
// who did not write it
func TestConversation_AuthorMismatchFallsBackToSummary(t *testing.T) {

	fixture := newConversationFixture(t)

	n := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>forged</p>")
	n.ObjectSummary = "what the notification saved"
	require.NoError(t, fixture.session.Collection("Notification").Save(&n, "test"))
	fixture.remote[n.ObjectURL].Map()[vocab.PropertyAttributedTo] = testCarol

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, 1)
	require.NotContains(t, string(view.Messages[0].HTML), "forged")
	require.Contains(t, string(view.Messages[0].HTML), "what the notification saved")

	// The real author is drawn normally
	fixture.remote[n.ObjectURL].Map()[vocab.PropertyAttributedTo] = testBob
	view, err = fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Contains(t, string(view.Messages[0].HTML), "forged")

	// A trailing slash on the author's address is the same author
	fixture.remote[n.ObjectURL].Map()[vocab.PropertyAttributedTo] = testBob + "/"
	view, err = fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Contains(t, string(view.Messages[0].HTML), "forged")
}

// TestConversation_UnreachableMessageFallsBackToSummary draws the saved plain-text summary, escaped
func TestConversation_UnreachableMessageFallsBackToSummary(t *testing.T) {

	fixture := newConversationFixture(t)

	n := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>fine</p>")
	delete(fixture.remote, n.ObjectURL)
	n.ObjectSummary = `5 < 6 & <b>bold</b>`
	require.NoError(t, fixture.session.Collection("Notification").Save(&n, "test"))

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, 1)
	require.Equal(t, "<p>5 &lt; 6 &amp; &lt;b&gt;bold&lt;/b&gt;</p>", string(view.Messages[0].HTML))
}

// TestConversation_EditedTime shows when an edited message was changed, and nothing for one that was not
func TestConversation_EditedTime(t *testing.T) {

	fixture := newConversationFixture(t)
	sent := fixture.send(t, fixture.alice, time.Date(2026, 1, 1, 10, 0, 0, 0, time.UTC).UnixMilli(), "<p>one</p>", testBob)
	sent.Value[vocab.PropertyUpdated] = "2026-01-01T11:00:00Z"
	require.NoError(t, fixture.session.Collection("Object").Save(&sent, "test"))
	fixture.send(t, fixture.alice, time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC).UnixMilli(), "<p>two</p>", testBob)

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, 2)
	require.True(t, view.Messages[0].IsEdited())
	require.Equal(t, time.Date(2026, 1, 1, 11, 0, 0, 0, time.UTC), view.Messages[0].Edited.UTC())
	require.False(t, view.Messages[1].IsEdited())
}

// directPollValue is a poll in a direct message, as a Question is stored
func directPollValue(id string, from string, to string, counts [2]int, hide bool) mapof.Any {

	value := mapof.Any{
		vocab.PropertyID:           id,
		vocab.PropertyType:         vocab.ActivityTypeQuestion,
		vocab.PropertyAttributedTo: from,
		vocab.PropertyContent:      "<p>lunch?</p>",
		vocab.PropertyTo:           []any{to},
		vocab.PropertyOneOf: []any{
			mapof.Any{"type": "Note", "name": "tacos", "replies": mapof.Any{"type": "Collection", "totalItems": counts[0]}},
			mapof.Any{"type": "Note", "name": "pizza", "replies": mapof.Any{"type": "Collection", "totalItems": counts[1]}},
		},
		model.PropertyVotersCount: counts[0] + counts[1],
		vocab.PropertyEndTime:     time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	}

	if hide {
		value[model.PropertyPollHideTotals] = true
	}

	return value
}

// TestConversation_PollViews draws a poll the User received as a ballot, with their own choices once they voted, and
// their own poll as its author sees it
func TestConversation_PollViews(t *testing.T) {

	fixture := newConversationFixture(t)

	n := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>lunch?</p>")
	fixture.remote[n.ObjectURL] = streams.NewDocument(directPollValue(n.ObjectURL, testBob, fixture.alice.ProfileURL, [2]int{3, 1}, false))

	mine := fixture.send(t, fixture.alice, 2000, "<p>x</p>", testBob)
	mine.Value = directPollValue(mine.Value.GetString(vocab.PropertyID), fixture.alice.ProfileURL, testBob, [2]int{0, 2}, true)
	require.NoError(t, fixture.session.Collection("Object").Save(&mine, "test"))

	// Before voting: a ballot, and the counts as the author's server reports them
	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, 2)

	received := view.Messages[0].Poll
	require.NotNil(t, received)
	require.True(t, received.CanVote)
	require.False(t, received.ShowResults())
	require.Equal(t, []string{"tacos", "pizza"}, []string{received.Options[0].Title, received.Options[1].Title})
	require.Equal(t, 3, received.Options[0].Votes)
	require.Equal(t, 4, received.VotersCount)

	// The User's own poll: its author has voted, and sees counts the others cannot
	authored := view.Messages[1].Poll
	require.NotNil(t, authored)
	require.True(t, authored.IsAuthor)
	require.True(t, authored.Voted)
	require.False(t, authored.CanVote)
	require.True(t, authored.ShowTotals)
	require.True(t, authored.OnlyAuthor)
	require.Equal(t, 2, authored.Options[1].Votes)

	// After voting: results, with their own choice marked, and no ballot
	fixture.service.ownVotes = func(_ data.Session, userID primitive.ObjectID, ids []string) map[string]model.PollVote {
		require.Equal(t, fixture.alice.UserID, userID, "ballots are looked up for the signed-in User only")
		vote := model.NewPollVote()
		vote.Choices = []int{1}
		return map[string]model.PollVote{n.ObjectURL: vote}
	}

	view, err = fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	received = view.Messages[0].Poll
	require.True(t, received.Voted)
	require.False(t, received.CanVote)
	require.True(t, received.ShowResults())
	require.True(t, received.Options[1].Chosen)
	require.False(t, received.Options[0].Chosen)
}

// TestConversation_Send sends to the thread's own people.  Who receives it is not something a request can
// choose, and the message is addressed like one sent through the API.
func TestConversation_Send(t *testing.T) {

	fixture := newConversationFixture(t)

	n := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>hello</p>", testCarol)
	groupID := ConversationIDFromKey(ReceivedConversationKey(n))

	require.NoError(t, fixture.service.Send(fixture.session, fixture.alice, groupID, "see you *there* @mallory", ""))

	sent, err := queryTestSent(fixture.session, fixture.alice.UserID, []string{vocab.ObjectTypeNote}, exp.All(), 100)
	require.NoError(t, err)
	require.Len(t, sent, 1)

	note := streams.NewDocument(sent[0].Value)
	require.ElementsMatch(t, []string{testBob, testCarol}, []string(sent[0].Permissions))
	require.ElementsMatch(t, []string{testBob, testCarol}, []string(note.Recipients()))
	require.False(t, note.IsPublic())
	require.False(t, addressesFollowers(note))
	require.Equal(t, fixture.alice.ProfileURL, note.AttributedTo().ID())
	require.Equal(t, n.ObjectURL, note.InReplyTo().ID(), "the reply answers the newest message")
	require.Contains(t, note.Content(), "see you")
	require.Len(t, note.Tag().Slice(), 2, "each person in the thread is mentioned")
	require.NotNil(t, note.Get(vocab.PropertyID))

	// It shows in the same thread
	view, err := fixture.service.Thread(fixture.session, fixture.alice, groupID)
	require.NoError(t, err)
	require.Len(t, view.Messages, 2)
	require.True(t, view.Messages[1].Mine)
}

// TestConversation_SendRefusals covers blank text, over-long text, and a thread that is not the User's
func TestConversation_SendRefusals(t *testing.T) {

	fixture := newConversationFixture(t)
	fixture.receive(t, fixture.mallory, testBob, "Bo", 1000, "<p>mallory's</p>")
	fixture.receive(t, fixture.alice, testAlice, "Ann", 1000, "<p>alice's</p>")

	bobThread := EncodeConversationID(testBob)
	annThread := EncodeConversationID(testAlice)

	err := fixture.service.Send(fixture.session, fixture.alice, annThread, "   ", "")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	err = fixture.service.Send(fixture.session, fixture.alice, annThread, strings.Repeat("a", model.StatusMaxCharacters+1), "")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	err = fixture.service.Send(fixture.session, fixture.alice, annThread, strings.Repeat("a", model.StatusMaxCharacters-5), "too long")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err), "the content warning counts too")

	// Alice cannot write into Mallory's thread, and so cannot reach Bo through it
	err = fixture.service.Send(fixture.session, fixture.alice, bobThread, "hello bo", "")
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))

	err = fixture.service.Send(fixture.session, fixture.alice, "c_***", "hello", "")
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))

	count, err := fixture.session.Collection("Object").Count(exp.All())
	require.NoError(t, err)
	require.Zero(t, count, "nothing was saved or sent")
}

// TestConversation_Edit edits the User's own message, and nothing about who receives it changes
func TestConversation_Edit(t *testing.T) {

	fixture := newConversationFixture(t)
	message := fixture.send(t, fixture.alice, 1000, "<p>old</p>", testBob, testCarol)

	require.NoError(t, fixture.service.Edit(fixture.session, fixture.alice, message.ObjectID.Hex(), "new *text*", "careful"))

	require.Len(t, fixture.edits, 1)
	require.Equal(t, fixture.alice.UserID, fixture.edits[0].userID)
	require.Equal(t, message.ObjectID, fixture.edits[0].objectID)
	require.Contains(t, fixture.edits[0].set[vocab.PropertyContent], "new")
	require.Equal(t, "careful", fixture.edits[0].set[vocab.PropertySummary])

	for _, property := range []string{vocab.PropertyTo, vocab.PropertyCC, vocab.PropertyTag, vocab.PropertyOneOf, vocab.PropertyAnyOf, vocab.PropertyAttributedTo} {
		require.NotContains(t, fixture.edits[0].set, property)
	}

	// The Update goes to the same people
	items, err := fixture.session.Collection("Outbox2").Count(exp.All())
	require.NoError(t, err)
	require.Equal(t, int64(1), items)
}

// TestConversation_EditOnlyTheAuthors is the IDOR check: another User cannot edit the message by its
// ID, and a message that someone else sent, a poll's choices, and a blank text are refused
func TestConversation_EditOnlyTheAuthors(t *testing.T) {

	fixture := newConversationFixture(t)
	message := fixture.send(t, fixture.alice, 1000, "<p>alice's</p>", testBob)
	received := fixture.receive(t, fixture.alice, testBob, "Bo", 2000, "<p>bo's</p>")

	// Mallory knows the ID
	err := fixture.service.Edit(fixture.session, fixture.mallory, message.ObjectID.Hex(), "defaced", "")
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))

	// Nobody edits a message they received, or one that is not an ID at all
	for _, token := range []string{
		conversationReceivedTokenPrefix + "aHR0cHM6Ly9iLmV4YW1wbGUvQGJvL25vdGVz",
		received.ObjectURL,
		primitive.NewObjectID().Hex(),
		"",
		"zzz",
	} {
		err = fixture.service.Edit(fixture.session, fixture.alice, token, "defaced", "")
		require.Equal(t, http.StatusNotFound, derp.ErrorCode(err), token)
	}

	err = fixture.service.Edit(fixture.session, fixture.alice, message.ObjectID.Hex(), "  ", "")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	err = fixture.service.Edit(fixture.session, fixture.alice, message.ObjectID.Hex(), strings.Repeat("a", model.StatusMaxCharacters+1), "")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	require.Empty(t, fixture.edits, "nothing was written")
}

// TestConversation_EditRefusesPublicAndFollowers confirms a stored message that names a public or followers
// audience is not edited from here, even by its author
func TestConversation_EditRefusesPublicAndFollowers(t *testing.T) {

	for _, address := range []string{vocab.NamespaceActivityStreamsPublic, "https://example.com/@me/pub/followers"} {

		fixture := newConversationFixture(t)
		message := fixture.send(t, fixture.alice, 1000, "<p>x</p>", testBob)
		message.Value[vocab.PropertyCC] = []any{address}
		require.NoError(t, fixture.session.Collection("Object").Save(&message, "test"))

		err := fixture.service.Edit(fixture.session, fixture.alice, message.ObjectID.Hex(), "now to everyone", "")
		require.Error(t, err, address)
		require.Empty(t, fixture.edits, address)
	}
}

// TestConversation_EditPollKeepsChoices allows editing a poll's text with no blank-text rule, and sends
// no poll fields
func TestConversation_EditPollKeepsChoices(t *testing.T) {

	fixture := newConversationFixture(t)
	message := fixture.send(t, fixture.alice, 1000, "<p>x</p>", testBob)
	message.Value = directPollValue(message.Value.GetString(vocab.PropertyID), fixture.alice.ProfileURL, testBob, [2]int{1, 1}, false)
	require.NoError(t, fixture.session.Collection("Object").Save(&message, "test"))

	require.NoError(t, fixture.service.Edit(fixture.session, fixture.alice, message.ObjectID.Hex(), "", ""))
	require.Len(t, fixture.edits, 1)
	require.NotContains(t, fixture.edits[0].set, vocab.PropertyOneOf)
	require.Contains(t, message.Value, vocab.PropertyOneOf)
}

// TestConversation_Vote votes only on a poll in a message the User was sent
func TestConversation_Vote(t *testing.T) {

	fixture := newConversationFixture(t)

	n := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>lunch?</p>")
	fixture.remote[n.ObjectURL] = streams.NewDocument(directPollValue(n.ObjectURL, testBob, fixture.alice.ProfileURL, [2]int{0, 0}, false))
	token := conversationReceivedTokenPrefix + base64url(n.ObjectURL)

	// Mallory presents Alice's token: no notification of hers, so nothing is voted
	err := fixture.service.Vote(fixture.session, fixture.mallory, token, []int{0})
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))
	require.Empty(t, fixture.votes)

	// A URL she was never sent, an own-message ID, and garbage
	for _, bad := range []string{
		conversationReceivedTokenPrefix + base64url("https://evil.example/poll"),
		primitive.NewObjectID().Hex(),
		conversationReceivedTokenPrefix + "***",
		"",
	} {
		err = fixture.service.Vote(fixture.session, fixture.alice, bad, []int{0})
		require.Equal(t, http.StatusNotFound, derp.ErrorCode(err), bad)
	}

	require.Empty(t, fixture.votes)

	require.NoError(t, fixture.service.Vote(fixture.session, fixture.alice, token, []int{1}))
	require.Equal(t, []string{n.ObjectURL}, fixture.votes)
}

// TestConversation_MarkRead marks only the User's own messages in the thread
func TestConversation_MarkRead(t *testing.T) {

	fixture := newConversationFixture(t)

	mine := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>one</p>")
	other := fixture.receive(t, fixture.mallory, testBob, "Bo", 1000, "<p>two</p>")
	elsewhere := fixture.receive(t, fixture.alice, testCarol, "Cy", 1000, "<p>three</p>")

	// Mallory's thread with Bo is not Alice's to mark, and Alice's own is
	require.NoError(t, fixture.service.MarkRead(fixture.session, fixture.alice, EncodeConversationID(testBob)))

	load := func(id primitive.ObjectID) model.Notification {
		result := model.NewNotification()
		require.NoError(t, fixture.session.Collection("Notification").Load(exp.Equal("_id", id), &result))
		return result
	}

	require.True(t, load(mine.NotificationID).IsRead())
	require.False(t, load(other.NotificationID).IsRead(), "another User's message stays unread")
	require.False(t, load(elsewhere.NotificationID).IsRead(), "another thread stays unread")

	err := fixture.service.MarkRead(fixture.session, fixture.alice, EncodeConversationID("https://nobody.example/@nobody"))
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))
}

// base64url encodes a value as a message token does
func base64url(value string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(value))
}

// queryTestNotifications stands in for Notification.QueryByUserID, which the in-memory database cannot run
// (it has no Query, and it cannot match a field whose bson tag has options like "omitempty").  It reads every
// Notification through an iterator and applies the very criteria the service built, scoped by the User as the real
// one is, then sorts and limits as the options ask.
func queryTestNotifications(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error) {

	result := make([]model.Notification, 0)
	iterator, err := session.Collection("Notification").Iterator(nil)

	if derp.IsNotFound(err) {
		return result, nil
	}

	if err != nil {
		return nil, err
	}

	all := exp.Equal("userId", userID).And(criteria)

	for {
		notification := model.NewNotification()

		if !iterator.Next(&notification) {
			break
		}

		if all.Match(notificationMatcher(notification)) {
			result = append(result, notification)
		}
	}

	slices.SortStableFunc(result, func(a model.Notification, b model.Notification) int {
		return int(b.CreateDate - a.CreateDate)
	})

	for _, item := range options {
		if limit, ok := item.(option.MaxRowsOption); ok {
			result = result[:min(len(result), int(limit))]
		}
	}

	return result, nil
}

// notificationMatcher matches the fields of a Notification that the conversation queries name
func notificationMatcher(notification model.Notification) exp.MatcherFunc {

	return func(predicate exp.Predicate) bool {

		var field any

		switch predicate.Field {
		case "userId":
			field = notification.UserID
		case "type":
			field = notification.Type
		case "subtype":
			field = notification.Subtype
		case "actor.profileUrl":
			field = notification.Actor.ProfileURL
		case "objectUrl":
			field = notification.ObjectURL
		case "createDate":
			field = notification.CreateDate
		case "readDate":
			field = notification.ReadDate
		default:
			panic("the test matcher does not know the field " + predicate.Field)
		}

		result, _ := compare.WithOperator(field, predicate.Operator, predicate.Value)
		return result
	}
}

// queryTestSent stands in for Object.QuerySentDirect, whose nested "value.type" criteria the in-memory
// database cannot match.  It reads the User's own Objects through an iterator, newest first, and keeps the
// types asked for.
func queryTestSent(session data.Session, userID primitive.ObjectID, types []string, criteria exp.Expression, limit int) ([]model.Object, error) {

	result := make([]model.Object, 0)
	iterator, err := session.Collection("Object").Iterator(exp.Equal("userId", userID))

	// A User who has sent nothing has no collection yet, in memory
	if derp.IsNotFound(err) {
		return result, nil
	}

	if err != nil {
		return nil, err
	}

	for {
		object := model.NewObject()

		if !iterator.Next(&object) {
			break
		}

		if slices.Contains(types, object.Value.GetString(vocab.PropertyType)) && criteria.Match(objectMatcher(object)) {
			result = append(result, object)
		}
	}

	slices.SortStableFunc(result, func(a model.Object, b model.Object) int {
		return int(b.CreateDate - a.CreateDate)
	})

	return result[:min(len(result), limit)], nil
}

// objectMatcher matches the fields of an Object that the sent-message queries name
func objectMatcher(object model.Object) exp.MatcherFunc {

	return func(predicate exp.Predicate) bool {

		switch predicate.Field {

		case "createDate":
			result, _ := compare.WithOperator(object.CreateDate, predicate.Operator, predicate.Value)
			return result

		case "permissions":
			// An array field is equal to a value that is one of its entries, as in the database
			return slices.Contains(object.Permissions, fmt.Sprint(predicate.Value))
		}

		panic("the test matcher does not know the field " + predicate.Field)
	}
}

// loadTestObject stands in for Object.LoadByID, which the in-memory database cannot run (its soft-delete
// criteria name a field it cannot match).  It finds the Object by its ID and its owner, as the real one does.
func loadTestObject(session data.Session, userID primitive.ObjectID, objectID primitive.ObjectID, result *model.Object) error {

	objects, err := queryTestSent(session, userID, sentMessageTypes, exp.All(), 1<<20)

	if err != nil {
		return err
	}

	for _, object := range objects {
		if object.ObjectID == objectID {
			*result = object
			return nil
		}
	}

	return derp.NotFound("test.loadTestObject", "Object not found")
}
