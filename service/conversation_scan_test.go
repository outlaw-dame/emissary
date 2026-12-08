package service

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// countingQueries wraps the fixture's database reads, so a test can see what a call asked for and how much
// it read.  Every User ID a read was scoped to, and every row it returned, are recorded.
type countingQueries struct {
	notificationCalls int
	notificationRows  int
	sentCalls         int
	sentRows          int
	maxLimit          int64
	userIDs           []primitive.ObjectID
}

func (counts *countingQueries) watch(fixture *conversationFixture) {

	notifications := fixture.service.queryNotifications
	sent := fixture.service.querySent

	fixture.service.queryNotifications = func(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error) {

		rows, err := notifications(session, userID, criteria, options...)
		counts.notificationCalls++
		counts.notificationRows += len(rows)
		counts.userIDs = append(counts.userIDs, userID)

		for _, item := range options {
			if limit, ok := item.(option.MaxRowsOption); ok {
				counts.maxLimit = max(counts.maxLimit, int64(limit))
			}
		}

		return rows, err
	}

	fixture.service.querySent = func(session data.Session, userID primitive.ObjectID, types []string, criteria exp.Expression, limit int) ([]model.Object, error) {

		rows, err := sent(session, userID, types, criteria, limit)
		counts.sentCalls++
		counts.sentRows += len(rows)
		counts.userIDs = append(counts.userIDs, userID)
		counts.maxLimit = max(counts.maxLimit, int64(limit))
		return rows, err
	}
}

// TestConversation_GroupThreadOlderThanTheOldCap confirms a group thread whose messages are all older than
// the newest 200 direct messages is still listed, can be read, and is replied to
func TestConversation_GroupThreadOlderThanTheOldCap(t *testing.T) {

	fixture := newConversationFixture(t)

	group := fixture.receive(t, fixture.alice, testCarol, "Cy", 1, "<p>the group's only message</p>", testBob)

	for index := 0; index < 250; index++ {
		fixture.receive(t, fixture.alice, testAlice, "Ann", int64(1000+index), fmt.Sprintf("<p>chatter %d</p>", index))
	}

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.Len(t, threads, 2)
	require.True(t, threads[1].IsGroup, "the old group is listed after Ann")
	require.True(t, threads[1].Unread)

	view, err := fixture.service.Thread(fixture.session, fixture.alice, threads[1].ID)
	require.NoError(t, err)
	require.False(t, view.IsEmpty())
	require.Len(t, view.Messages, 1)
	require.Equal(t, "the group's only message", plainText(string(view.Messages[0].HTML)))

	require.NoError(t, fixture.service.Send(fixture.session, fixture.alice, threads[1].ID, "answering the group", ""))

	sent, err := queryTestSent(fixture.session, fixture.alice.UserID, sentMessageTypes, exp.All(), 10)
	require.NoError(t, err)
	require.Len(t, sent, 1)
	require.ElementsMatch(t, []string{testCarol, testBob}, []string(sent[0].Permissions))

	note := streams.NewDocument(sent[0].Value)
	require.Contains(t, note.Content(), "answering the group")
	require.Equal(t, group.ObjectURL, note.InReplyTo().ID(), "the reply answers the group's message")
}

// TestConversation_ThreadReadsBeyondTheOldCap confirms the newest messages of a busy group are all there, with
// plenty of other people's messages in between
func TestConversation_ThreadReadsBeyondTheOldCap(t *testing.T) {

	fixture := newConversationFixture(t)

	for index := 0; index < 130; index++ {
		fixture.receive(t, fixture.alice, testCarol, "Cy", int64(10+index*3), fmt.Sprintf("<p>group %d</p>", index), testBob)
		fixture.receive(t, fixture.alice, testAlice, "Ann", int64(11+index*3), "<p>noise</p>")
		fixture.receive(t, fixture.alice, testAlice, "Ann", int64(12+index*3), "<p>noise</p>")
	}

	groupID := ConversationIDFromKey(ConversationKey([]string{testCarol, testBob}))

	view, err := fixture.service.Thread(fixture.session, fixture.alice, groupID)
	require.NoError(t, err)
	require.Len(t, view.Messages, ConversationMessagesPageSize)
	require.Equal(t, "<p>group 129</p>", string(view.Messages[len(view.Messages)-1].HTML))
	require.Equal(t, "<p>group 30</p>", string(view.Messages[0].HTML))
}

// TestConversation_SentMessagesBeyondTheOldCap confirms the User's own messages in a thread are found even
// when they sent hundreds of public notes since
func TestConversation_SentMessagesBeyondTheOldCap(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.send(t, fixture.alice, 5, "<p>an old direct message</p>", testBob)

	for index := 0; index < 250; index++ {
		fixture.send(t, fixture.alice, int64(1000+index), "<p>public post</p>", vocab.NamespaceActivityStreamsPublic)
	}

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	require.Equal(t, "an old direct message", threads[0].Snippet)

	view, err := fixture.service.Thread(fixture.session, fixture.alice, EncodeConversationID(testBob))
	require.NoError(t, err)
	require.Len(t, view.Messages, 1)
	require.True(t, view.Messages[0].Mine)
}

// TestConversation_OldUnreadMessageStillMarksTheThread confirms a thread is unread when only an old message
// in it is, even though newer read ones fill the first pages
func TestConversation_OldUnreadMessageStillMarksTheThread(t *testing.T) {

	fixture := newConversationFixture(t)

	fixture.receive(t, fixture.alice, testBob, "Bo", 1, "<p>never opened</p>")

	for index := 0; index < 250; index++ {
		message := fixture.receive(t, fixture.alice, testBob, "Bo", int64(1000+index), "<p>read</p>")
		message.MarkRead()
		require.NoError(t, fixture.session.Collection("Notification").Save(&message, "test"))
	}

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 1)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	require.True(t, threads[0].Unread)
}

// TestConversation_ScansAreScopedToTheUser confirms every read in every path names the signed-in User, and
// that another User's busy inbox never shows up
func TestConversation_ScansAreScopedToTheUser(t *testing.T) {

	fixture := newConversationFixture(t)
	counts := &countingQueries{}
	counts.watch(fixture)

	for index := 0; index < 150; index++ {
		fixture.receive(t, fixture.mallory, testBob, "Secret Bo", int64(1000+index), "<p>private</p>", testCarol)
		fixture.send(t, fixture.mallory, int64(1000+index), "<p>private reply</p>", testBob)
	}

	fixture.receive(t, fixture.alice, testAlice, "Ann", 10, "<p>for alice</p>")
	groupID := ConversationIDFromKey(ConversationKey([]string{testBob, testCarol}))

	threads, err := fixture.service.Threads(fixture.session, fixture.alice, 10)
	require.NoError(t, err)
	require.Len(t, threads, 1)
	require.Equal(t, "Ann", threads[0].Title)

	for _, id := range []string{groupID, EncodeConversationID(testBob)} {

		view, err := fixture.service.Thread(fixture.session, fixture.alice, id)
		require.NoError(t, err)
		require.True(t, view.IsEmpty(), "Mallory's thread is not Alice's")

		change, err := fixture.service.Changed(fixture.session, fixture.alice, id, 0)
		require.NoError(t, err)
		require.Equal(t, ConversationChange{}, change)

		require.Equal(t, http.StatusNotFound, derp.ErrorCode(fixture.service.Send(fixture.session, fixture.alice, id, "hello", "")))
		require.Equal(t, http.StatusNotFound, derp.ErrorCode(fixture.service.MarkRead(fixture.session, fixture.alice, id)))
	}

	require.NotEmpty(t, counts.userIDs)

	for _, userID := range counts.userIDs {
		require.Equal(t, fixture.alice.UserID, userID, "no read is made for anyone but the signed-in User")
	}
}

// TestConversation_ActionsReadOnlyWhatTheyNeed confirms Send and the live refresh check stop after the first page
// of a long thread, where they used to read the whole of it
func TestConversation_ActionsReadOnlyWhatTheyNeed(t *testing.T) {

	fixture := newConversationFixture(t)

	for index := 0; index < 450; index++ {
		fixture.receive(t, fixture.alice, testBob, "Bo", int64(1000+index), "<p>hello</p>")
	}

	counts := &countingQueries{}
	counts.watch(fixture)

	change, err := fixture.service.Changed(fixture.session, fixture.alice, EncodeConversationID(testBob), 0)
	require.NoError(t, err)
	require.Equal(t, 1, counts.notificationCalls)
	require.LessOrEqual(t, counts.notificationRows, ConversationPageSize)
	require.True(t, change.Changed)
	require.Equal(t, int64(1449), change.Cursor)

	*counts = countingQueries{}
	require.NoError(t, fixture.service.Send(fixture.session, fixture.alice, EncodeConversationID(testBob), "a reply", ""))
	require.Equal(t, 1, counts.notificationCalls, "the newest page is enough")
	require.LessOrEqual(t, counts.notificationRows, ConversationPageSize)

	*counts = countingQueries{}
	require.NoError(t, fixture.service.Edit(fixture.session, fixture.alice, mostRecentSentToken(t, fixture), "edited", ""))
	require.Zero(t, counts.notificationCalls, "an edit does not read the thread")
}

// mostRecentSentToken returns the token of Alice's newest sent message
func mostRecentSentToken(t *testing.T, fixture *conversationFixture) string {
	sent, err := queryTestSent(fixture.session, fixture.alice.UserID, sentMessageTypes, exp.All(), 1)
	require.NoError(t, err)
	require.Len(t, sent, 1)
	return sent[0].ObjectID.Hex()
}

// TestConversation_Changed confirms the live refresh check follows the newest message and says nothing about
// a thread that is not the User's
func TestConversation_Changed(t *testing.T) {

	fixture := newConversationFixture(t)
	fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>one</p>")
	fixture.receive(t, fixture.mallory, testCarol, "Cy", 5000, "<p>mallory's</p>")
	id := EncodeConversationID(testBob)

	view, err := fixture.service.Thread(fixture.session, fixture.alice, id)
	require.NoError(t, err)
	require.Equal(t, int64(1000), view.Cursor)

	change, err := fixture.service.Changed(fixture.session, fixture.alice, id, view.Cursor)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 1000, Changed: false}, change)

	fixture.receive(t, fixture.alice, testBob, "Bo", 2000, "<p>two</p>")

	change, err = fixture.service.Changed(fixture.session, fixture.alice, id, view.Cursor)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 2000, Changed: true}, change)

	// A reply the User sends moves the cursor too
	fixture.send(t, fixture.alice, 3000, "<p>mine</p>", testBob)
	change, err = fixture.service.Changed(fixture.session, fixture.alice, id, 2000)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 3000, Changed: true}, change)

	// Mallory's thread, a thread that never existed, and a malformed ID all answer alike
	for _, other := range []string{EncodeConversationID(testCarol), EncodeConversationID("https://nobody.example/@nobody"), "nonsense"} {
		change, err = fixture.service.Changed(fixture.session, fixture.alice, other, 0)
		require.NoError(t, err)
		require.Equal(t, ConversationChange{}, change, other)
	}

	change, err = fixture.service.Changed(fixture.session, nil, id, 0)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{}, change)
}

// TestConversation_MarkReadReachesOldUnreadMessages confirms every unread message of the thread is cleared,
// including ones past the first page, and no one else's
func TestConversation_MarkReadReachesOldUnreadMessages(t *testing.T) {

	fixture := newConversationFixture(t)

	var mine []model.Notification

	for index := 0; index < 230; index++ {
		mine = append(mine, fixture.receive(t, fixture.alice, testBob, "Bo", int64(1000+index), "<p>hello</p>"))
	}

	others := fixture.receive(t, fixture.mallory, testBob, "Bo", 1, "<p>mallory's</p>")

	require.NoError(t, fixture.service.MarkRead(fixture.session, fixture.alice, EncodeConversationID(testBob)))

	for _, message := range mine {
		loaded := model.NewNotification()
		require.NoError(t, fixture.session.Collection("Notification").Load(exp.Equal("_id", message.NotificationID), &loaded))
		require.True(t, loaded.IsRead())
	}

	loaded := model.NewNotification()
	require.NoError(t, fixture.session.Collection("Notification").Load(exp.Equal("_id", others.NotificationID), &loaded))
	require.False(t, loaded.IsRead())
}

// TestScanNewestFirst_TiesAcrossPages confirms rows that share a timestamp come out in one stable order, none
// repeated and none skipped, however the page boundaries fall
func TestScanNewestFirst_TiesAcrossPages(t *testing.T) {

	// 37 timestamps shared by 7 rows each, so a page of 100 always ends in the middle of a run
	rows := []model.Notification{}

	for stamp := 0; stamp < 37; stamp++ {
		for copyNumber := 0; copyNumber < 7; copyNumber++ {
			row := model.NewNotification()
			row.CreateDate = int64(1000 + stamp)
			rows = append(rows, row)
		}
	}

	expected := slices.Clone(rows)
	slices.SortFunc(expected, func(a model.Notification, b model.Notification) int {
		if a.CreateDate != b.CreateDate {
			return int(b.CreateDate - a.CreateDate)
		}
		return strings.Compare(b.NotificationID.Hex(), a.NotificationID.Hex())
	})

	// The database gives a run of equal timestamps in whatever order it likes, which is made up here
	shuffled := slices.Clone(rows)
	slices.Reverse(shuffled)

	query := pagedFake(shuffled, nil)
	result := []model.Notification{}

	err := scanNotifications(nil, primitive.NewObjectID(), query, exp.All(), func(page []model.Notification) bool {
		result = append(result, page...)
		return true
	})

	require.NoError(t, err)
	require.Len(t, result, len(expected))

	for index := range expected {
		require.Equal(t, expected[index].NotificationID, result[index].NotificationID, "row %d", index)
	}
}

// TestScanNewestFirst_Bounds confirms no read asks for more than a page, and a scan of an endless inbox
// stops after the most pages allowed
func TestScanNewestFirst_Bounds(t *testing.T) {

	calls := 0
	limits := []int64{}
	date := int64(1 << 40)

	endless := func(_ data.Session, _ primitive.ObjectID, _ exp.Expression, options ...option.Option) ([]model.Notification, error) {

		calls++

		for _, item := range options {
			if limit, ok := item.(option.MaxRowsOption); ok {
				limits = append(limits, int64(limit))
			}
		}

		page := make([]model.Notification, ConversationPageSize)

		for index := range page {
			page[index] = model.NewNotification()
			date--
			page[index].CreateDate = date
		}

		return page, nil
	}

	seen := 0

	err := scanNotifications(nil, primitive.NewObjectID(), endless, exp.All(), func(page []model.Notification) bool {
		seen += len(page)
		return true
	})

	require.NoError(t, err)
	require.Equal(t, ConversationMaxPages, calls)
	require.Equal(t, ConversationMaxPages*(ConversationPageSize-1), seen, "each full page holds back its last row, which the next page starts with")

	for _, limit := range limits {
		require.Equal(t, int64(ConversationPageSize), limit)
	}

	// A visitor that has what it wants ends the scan at once
	calls = 0
	err = scanNotifications(nil, primitive.NewObjectID(), endless, exp.All(), func([]model.Notification) bool { return false })
	require.NoError(t, err)
	require.Equal(t, 1, calls)
}

// TestScanNewestFirst_ReportsErrors confirms a failed read ends the scan with the error
func TestScanNewestFirst_ReportsErrors(t *testing.T) {

	failing := func(data.Session, primitive.ObjectID, exp.Expression, ...option.Option) ([]model.Notification, error) {
		return nil, derp.Internal("test", "the database is down")
	}

	err := scanNotifications(nil, primitive.NewObjectID(), failing, exp.All(), func([]model.Notification) bool { return true })
	require.Error(t, err)

	_, err = ScanReceived(nil, primitive.NewObjectID(), failing, exp.All(), 5, ReceivedConversationKey)
	require.Error(t, err)
}

// pagedFake stands in for a database holding `rows` that reads them in the order given: it applies the
// createDate cursor the scan built and the page limit, and nothing else
func pagedFake(rows []model.Notification, userIDs *[]primitive.ObjectID) NotificationQuery {

	return func(_ data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error) {

		if userIDs != nil {
			*userIDs = append(*userIDs, userID)
		}

		matched := []model.Notification{}

		for _, row := range rows {
			if criteria.Match(notificationMatcher(row)) {
				matched = append(matched, row)
			}
		}

		// The database sorts by createDate only, newest first; equal ones stay as they are
		slices.SortStableFunc(matched, func(a model.Notification, b model.Notification) int {
			return int(b.CreateDate - a.CreateDate)
		})

		for _, item := range options {
			if limit, ok := item.(option.MaxRowsOption); ok {
				matched = matched[:min(len(matched), int(limit))]
			}
		}

		return matched, nil
	}
}

// TestScanReceived_StopsOnceFull confirms the scan reads no more pages than the list needs
func TestScanReceived_StopsOnceFull(t *testing.T) {

	rows := []model.Notification{}

	for index := 0; index < 1000; index++ {
		row := model.NewNotification()
		row.Type = model.NotificationTypeDirect
		row.CreateDate = int64(10000 - index)
		row.Actor = model.PersonLink{ProfileURL: fmt.Sprintf("https://r.example/@p%d", index%4)}
		row.ReadDate = 0
		rows = append(rows, row)
	}

	reads := 0
	query := pagedFake(rows, nil)

	counting := func(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error) {
		reads++
		return query(session, userID, criteria, options...)
	}

	groups, err := ScanReceived(nil, primitive.NewObjectID(), counting, exp.All(), 3, func(message model.Notification) string { return message.Actor.ProfileURL })
	require.NoError(t, err)
	require.Len(t, groups, 3)
	require.Equal(t, 2, reads, "one page holds all three people, and one read looks for older unread messages")

	for _, group := range groups {
		require.False(t, group.Unread)
	}
}

// TestConversation_GroupChangedReadsOnlyWhatArrived confirms the live check on a quiet group in a busy
// inbox reads the whole inbox once, and after that only the messages that came in since the last check
func TestConversation_GroupChangedReadsOnlyWhatArrived(t *testing.T) {

	fixture := newConversationFixture(t)
	group := fixture.receive(t, fixture.alice, testCarol, "Cy", 5, "<p>the group's last word</p>", testBob)

	for index := 0; index < 450; index++ {
		fixture.receive(t, fixture.alice, testAlice, "Ann", int64(1000+index), "<p>chatter</p>")
	}

	id := ConversationIDFromKey(ReceivedConversationKey(group))
	counts := &countingQueries{}
	counts.watch(fixture)

	// The first check has to read down to the group's message
	change, err := fixture.service.Changed(fixture.session, fixture.alice, id, 5)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 5, Changed: false}, change)
	require.GreaterOrEqual(t, counts.notificationCalls, 5)

	// Later checks only look at what is newer than the last one saw
	for round := 0; round < 3; round++ {
		*counts = countingQueries{}
		change, err = fixture.service.Changed(fixture.session, fixture.alice, id, 5)
		require.NoError(t, err)
		require.False(t, change.Changed)
		require.Equal(t, 1, counts.notificationCalls)
		require.Equal(t, 1, counts.sentCalls)
		require.LessOrEqual(t, counts.notificationRows, 2)
		require.Zero(t, counts.sentRows)
	}

	// Unrelated mail arriving costs a read of just that mail, and says nothing changed
	fixture.receive(t, fixture.alice, testAlice, "Ann", 3000, "<p>more chatter</p>")
	*counts = countingQueries{}
	change, err = fixture.service.Changed(fixture.session, fixture.alice, id, 5)
	require.NoError(t, err)
	require.False(t, change.Changed)
	require.Equal(t, 1, counts.notificationCalls)
	require.LessOrEqual(t, counts.notificationRows, 2)

	// A new group message is seen, and so is a reply the User sends
	fixture.receive(t, fixture.alice, testBob, "Bo", 4000, "<p>back again</p>", testCarol)
	change, err = fixture.service.Changed(fixture.session, fixture.alice, id, 5)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 4000, Changed: true}, change)

	fixture.send(t, fixture.alice, 5000, "<p>mine</p>", testCarol, testBob)
	change, err = fixture.service.Changed(fixture.session, fixture.alice, id, 4000)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 5000, Changed: true}, change)

	for _, userID := range counts.userIDs {
		require.Equal(t, fixture.alice.UserID, userID)
	}
}

// TestConversation_GroupChangedDoesNotTrustOldAnswers confirms what is remembered about a group expires, so a
// message that went away is noticed, and that one User's answer is never given to another
func TestConversation_GroupChangedDoesNotTrustOldAnswers(t *testing.T) {

	fixture := newConversationFixture(t)
	first := fixture.receive(t, fixture.alice, testCarol, "Cy", 100, "<p>one</p>", testBob)
	id := ConversationIDFromKey(ReceivedConversationKey(first))

	// Mallory has no messages in that group, even though Alice does
	change, err := fixture.service.Changed(fixture.session, fixture.alice, id, 100)
	require.NoError(t, err)
	require.Equal(t, int64(100), change.Cursor)

	change, err = fixture.service.Changed(fixture.session, fixture.mallory, id, 100)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{}, change)

	// Forgetting happens by age: backdate the entry past its lifetime and the next check reads from the top
	name := fixture.alice.UserID.Hex() + "|" + ReceivedConversationKey(first)
	entry, found := fixture.service.groupChecks.entries[name]
	require.True(t, found)
	entry.at = entry.at.Add(-2 * groupCheckLifetime)
	fixture.service.groupChecks.entries[name] = entry

	counts := &countingQueries{}
	counts.watch(fixture)

	change, err = fixture.service.Changed(fixture.session, fixture.alice, id, 100)
	require.NoError(t, err)
	require.Equal(t, int64(100), change.Cursor)
	require.Equal(t, 1, counts.notificationCalls)
	require.Equal(t, int64(100), fixture.service.groupChecks.entries[name].receivedSeen)
	require.WithinDuration(t, time.Now(), fixture.service.groupChecks.entries[name].at, time.Minute, "a fresh entry replaced the old one")
}

// TestConversation_GroupChecksStayBounded confirms the table of remembered groups does not grow without limit
func TestConversation_GroupChecksStayBounded(t *testing.T) {

	checks := newGroupChecks()
	now := time.Now()

	for index := 0; index < groupCheckLimit*2; index++ {
		checks.set(fmt.Sprint(index), groupCheck{received: 1, at: now})
		require.LessOrEqual(t, len(checks.entries), groupCheckLimit)
	}

	_, found := checks.get(fmt.Sprint(groupCheckLimit*2-1), now)
	require.True(t, found, "the newest entry survives")

	_, found = checks.get(fmt.Sprint(groupCheckLimit*2-1), now.Add(groupCheckLifetime))
	require.False(t, found, "an entry past its lifetime is dropped")
}

// TestConversation_MarkReadOfGroupsAndMissingThreads confirms a group's unread messages are cleared, a thread
// with nothing unread is a quiet success, and a thread that is not the User's is not found
func TestConversation_MarkReadOfGroupsAndMissingThreads(t *testing.T) {

	fixture := newConversationFixture(t)
	message := fixture.receive(t, fixture.alice, testCarol, "Cy", 100, "<p>hi all</p>", testBob)
	id := ConversationIDFromKey(ReceivedConversationKey(message))

	require.NoError(t, fixture.service.MarkRead(fixture.session, fixture.alice, id))

	loaded := model.NewNotification()
	require.NoError(t, fixture.session.Collection("Notification").Load(exp.Equal("_id", message.NotificationID), &loaded))
	require.True(t, loaded.IsRead())

	require.NoError(t, fixture.service.MarkRead(fixture.session, fixture.alice, id), "nothing left to clear")
	require.True(t, derp.IsNotFound(fixture.service.MarkRead(fixture.session, fixture.mallory, id)))
	require.True(t, derp.IsNotFound(fixture.service.MarkRead(fixture.session, fixture.alice, "nonsense")))
}

// scanFixtureRows builds `count` direct messages, newest first, one per index, whose sender and read state
// the caller chooses
func scanFixtureRows(count int, sender func(index int) string, read func(index int) bool) []model.Notification {

	rows := make([]model.Notification, 0, count)

	for index := 0; index < count; index++ {
		row := model.NewNotification()
		row.NotificationID = primitive.NewObjectID()
		row.Type = model.NotificationTypeDirect
		row.CreateDate = int64(100000 - index)
		row.Actor = model.PersonLink{ProfileURL: sender(index)}

		if read(index) {
			row.ReadDate = 1
		}

		rows = append(rows, row)
	}

	return rows
}

// countReads wraps a query so a test can count how many database reads were made
func countReads(query NotificationQuery, reads *int) NotificationQuery {

	return func(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error) {
		*reads++
		return query(session, userID, criteria, options...)
	}
}

func senderKey(message model.Notification) string { return message.Actor.ProfileURL }

// TestScanReceived_UnreadScanStopsEarly confirms the second scan, which looks for old unread messages, ends as
// soon as it has nothing left to find, and never reads past the bound
func TestScanReceived_UnreadScanStopsEarly(t *testing.T) {

	person := func(index int) string { return fmt.Sprintf("https://r.example/@p%d", index%3) }

	t.Run("an inbox with nothing unread costs one extra read", func(t *testing.T) {

		rows := scanFixtureRows(1000, person, func(int) bool { return true })
		reads := 0

		groups, err := ScanReceived(nil, primitive.NewObjectID(), countReads(pagedFake(rows, nil), &reads), exp.All(), 3, senderKey)
		require.NoError(t, err)
		require.Len(t, groups, 3)
		require.Equal(t, 2, reads, "the first page fills the list, and the unread read comes back empty")
	})

	t.Run("it stops once every conversation is known to be unread", func(t *testing.T) {

		rows := scanFixtureRows(1000, person, func(int) bool { return false })
		reads := 0

		groups, err := ScanReceived(nil, primitive.NewObjectID(), countReads(pagedFake(rows, nil), &reads), exp.All(), 3, senderKey)
		require.NoError(t, err)
		require.Equal(t, 2, reads)

		for _, group := range groups {
			require.True(t, group.Unread)
		}
	})

	t.Run("an old unread message is still found, within the bound", func(t *testing.T) {

		// The newest 100 messages are read and fill the list.  Everything older is unread and from strangers,
		// except one old unread message from p1, which the follow-up scan has to reach.
		sender := func(index int) string {
			if index == 650 {
				return "https://r.example/@p1"
			}
			if index < 100 {
				return person(index)
			}
			return fmt.Sprintf("https://r.example/@stranger%d", index)
		}

		rows := scanFixtureRows(1000, sender, func(index int) bool { return index < 100 })
		reads := 0

		groups, err := ScanReceived(nil, primitive.NewObjectID(), countReads(pagedFake(rows, nil), &reads), exp.All(), 3, senderKey)
		require.NoError(t, err)
		require.LessOrEqual(t, reads, 1+ConversationMaxPages)

		unread := 0

		for _, group := range groups {
			if group.Unread {
				unread++
				require.Equal(t, "https://r.example/@p1", group.ActorURL)
			}
		}

		require.Equal(t, 1, unread)
	})
}

// TestConversation_MarkReadIsOneBatch confirms a thread's unread messages are cleared by one update that names
// only those messages, not saved one at a time
func TestConversation_MarkReadIsOneBatch(t *testing.T) {

	fixture := newConversationFixture(t)

	var unread []primitive.ObjectID

	for index := range 30 {
		n := fixture.receive(t, fixture.alice, testBob, "Bo", int64(1000+index), "<p>hi</p>")
		unread = append(unread, n.NotificationID)
	}

	elsewhere := fixture.receive(t, fixture.alice, testCarol, "Cy", 1000, "<p>other thread</p>")
	theirs := fixture.receive(t, fixture.mallory, testBob, "Bo", 1000, "<p>mallory's</p>")

	require.NoError(t, fixture.service.MarkRead(fixture.session, fixture.alice, EncodeConversationID(testBob)))

	require.Len(t, fixture.marks, 1, "one update for the whole thread")
	require.ElementsMatch(t, unread, fixture.marks[0])
	require.NotContains(t, fixture.marks[0], elsewhere.NotificationID)
	require.NotContains(t, fixture.marks[0], theirs.NotificationID)

	// Clearing rows tells the User's other views, once, and only for that User
	require.Equal(t, []primitive.ObjectID{fixture.alice.UserID}, fixture.logged)

	// Nothing left to clear means no update at all, and no entry in the log
	require.NoError(t, fixture.service.MarkRead(fixture.session, fixture.alice, EncodeConversationID(testBob)))
	require.Len(t, fixture.marks, 1)
	require.Len(t, fixture.logged, 1)
}

// TestConversation_MarkReadFailureIsReported confirms a failed update is an error, not a silent success
func TestConversation_MarkReadFailureIsReported(t *testing.T) {

	fixture := newConversationFixture(t)
	fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>hi</p>")

	fixture.service.markRead = func(data.Session, primitive.ObjectID, []primitive.ObjectID, int64) error {
		return errors.New("database is down")
	}

	require.Error(t, fixture.service.MarkRead(fixture.session, fixture.alice, EncodeConversationID(testBob)))
	require.Empty(t, fixture.logged, "a read that failed changed nothing to announce")
}

// TestConversation_NoSuchGroupIsScannedOncePerLifetime confirms polling a group ID with no messages reads the
// database once, not on every poll, and that a message that arrives is still seen once the answer expires
func TestConversation_NoSuchGroupIsScannedOncePerLifetime(t *testing.T) {

	fixture := newConversationFixture(t)
	made := ConversationIDFromKey(ConversationKey([]string{testBob, testCarol}))

	counts := &countingQueries{}
	counts.watch(fixture)

	for range 5 {
		change, err := fixture.service.Changed(fixture.session, fixture.alice, made, 0)
		require.NoError(t, err)
		require.Equal(t, ConversationChange{}, change)
	}

	require.Equal(t, 1, counts.notificationCalls, "only the first poll read the database")

	// Another User polling the same ID has an answer of their own
	_, err := fixture.service.Changed(fixture.session, fixture.mallory, made, 0)
	require.NoError(t, err)
	require.Equal(t, 2, counts.notificationCalls)

	// A message arrives, and the next poll after the answer expires finds it
	first := fixture.receive(t, fixture.alice, testBob, "Bo", 100, "<p>hi</p>", testCarol)
	require.Equal(t, made, ConversationIDFromKey(ReceivedConversationKey(first)))

	name := fixture.alice.UserID.Hex() + "|" + ReceivedConversationKey(first)
	fixture.service.groupChecks.missing[name] = time.Now().Add(-2 * missingGroupLifetime)

	change, err := fixture.service.Changed(fixture.session, fixture.alice, made, 0)
	require.NoError(t, err)
	require.Equal(t, ConversationChange{Cursor: 100, Changed: true}, change)
	require.NotContains(t, fixture.service.groupChecks.missing, name, "a thread with messages is no longer missing")
}

// TestConversation_MissingGroupsStayBounded confirms the table of missing threads cannot grow without limit
func TestConversation_MissingGroupsStayBounded(t *testing.T) {

	checks := newGroupChecks()
	now := time.Now()

	for index := 0; index < missingGroupLimit*3; index++ {
		checks.markMissing(fmt.Sprint(index), now)
		require.LessOrEqual(t, len(checks.missing), missingGroupLimit)
	}

	require.True(t, checks.isMissing(fmt.Sprint(missingGroupLimit*3-1), now))
	require.False(t, checks.isMissing(fmt.Sprint(missingGroupLimit*3-1), now.Add(missingGroupLifetime)), "an old answer expires")
	require.Empty(t, checks.entries, "made-up IDs never touch the table of real threads")

	var none *groupChecks
	none.markMissing("x", now)
	require.False(t, none.isMissing("x", now))
}

// TestConversation_ReplyToABigGroupIsRefused confirms a reply goes to a group of up to the cap and no more,
// and that the thread says whether it can be answered from here
func TestConversation_ReplyToABigGroupIsRefused(t *testing.T) {

	build := func(others int) (*conversationFixture, string) {
		fixture := newConversationFixture(t)
		people := make([]string, 0, others)
		for index := range others {
			people = append(people, fmt.Sprintf("https://p%d.example/@p", index))
		}
		n := fixture.receive(t, fixture.alice, testBob, "Bo", 1000, "<p>hi all</p>", people...)
		return fixture, ConversationIDFromKey(ReceivedConversationKey(n))
	}

	// The sender plus nine others is ten people: allowed
	fixture, id := build(ConversationMaxReplyRecipients - 1)
	view, err := fixture.service.Thread(fixture.session, fixture.alice, id)
	require.NoError(t, err)
	require.True(t, view.CanReply)
	require.Len(t, view.Participants, ConversationMaxReplyRecipients, "the template can list everyone who gets the reply")
	require.NoError(t, fixture.service.Send(fixture.session, fixture.alice, id, "ok", ""))

	// One more is not
	fixture, id = build(ConversationMaxReplyRecipients)
	view, err = fixture.service.Thread(fixture.session, fixture.alice, id)
	require.NoError(t, err)
	require.False(t, view.CanReply)
	require.Len(t, view.Messages, 1, "it can still be read")

	err = fixture.service.Send(fixture.session, fixture.alice, id, "to everyone", "")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	count, err := fixture.session.Collection("Object").Count(exp.All())
	require.NoError(t, err)
	require.Zero(t, count, "nothing was sent")
}

// TestConversation_EditOnlyMessagesInAConversation confirms a User's own object that is not part of a
// conversation cannot be edited through a message token
func TestConversation_EditOnlyMessagesInAConversation(t *testing.T) {

	fixture := newConversationFixture(t)

	noRecipients := fixture.send(t, fixture.alice, 1000, "<p>draft</p>", testBob)
	noRecipients.Permissions = nil
	require.NoError(t, fixture.session.Collection("Object").Save(&noRecipients, "test"))

	onlyMe := fixture.send(t, fixture.alice, 2000, "<p>note to self</p>", fixture.alice.ProfileURL)
	onlyMe.Permissions = []string{fixture.alice.ActivityPubURL()}
	require.NoError(t, fixture.session.Collection("Object").Save(&onlyMe, "test"))

	public := fixture.send(t, fixture.alice, 3000, "<p>to the world</p>", testBob)
	public.Permissions = []string{vocab.NamespaceActivityStreamsPublic, testBob}
	require.NoError(t, fixture.session.Collection("Object").Save(&public, "test"))

	article := fixture.send(t, fixture.alice, 4000, "<p>essay</p>", testBob)
	article.Value[vocab.PropertyType] = vocab.ObjectTypeArticle
	require.NoError(t, fixture.session.Collection("Object").Save(&article, "test"))

	for name, object := range map[string]model.Object{"no recipients": noRecipients, "only me": onlyMe, "public": public, "article": article} {
		err := fixture.service.Edit(fixture.session, fixture.alice, object.ObjectID.Hex(), "changed", "")
		require.Equal(t, http.StatusNotFound, derp.ErrorCode(err), name)
	}

	require.Empty(t, fixture.edits, "nothing was written")

	// A message in a conversation still edits
	real := fixture.send(t, fixture.alice, 5000, "<p>hello</p>", testBob)
	require.NoError(t, fixture.service.Edit(fixture.session, fixture.alice, real.ObjectID.Hex(), "hello again", ""))
	require.Len(t, fixture.edits, 1)
}
