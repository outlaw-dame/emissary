package service

import (
	"encoding/base64"
	"fmt"
	"html"
	"html/template"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/EmissarySocial/emissary/tools/markdown"
	"github.com/EmissarySocial/emissary/tools/mentionlinks"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Conversation reads and writes the signed-in User's direct and group messages for the web conversation
// view.  Every method takes the User it works for and scopes each query by that User's ID, so a thread or
// a message that belongs to someone else is not found, and cannot be told apart from one that never existed.
// The User always comes from the builder (the session), never from a request value.
type Conversation struct {
	activityService     *ActivityStream
	contentService      *Content
	notificationService *Notification
	objectService       *Object
	pollService         *Poll

	// What the service needs from the database, the network and ballots, as functions so a test can stand in for them
	loadObject         func(session data.Session, userID primitive.ObjectID, objectID primitive.ObjectID, result *model.Object) error
	querySent          SentQuery
	queryNotifications NotificationQuery
	loadRemote         func(userID primitive.ObjectID, url string, fresh bool) (streams.Document, error)
	ownVotes           func(session data.Session, userID primitive.ObjectID, pollIDs []string) map[string]model.PollVote
	castVote           func(session data.Session, user *model.User, question streams.Document, choices []int) error
	markRead           func(session data.Session, userID primitive.ObjectID, notificationIDs []primitive.ObjectID, readDate int64) error
	appendLog          func(session data.Session, userID primitive.ObjectID)

	groupChecks *groupChecks // what Changed last learned about each group thread
}

const (
	// ConversationThreadsPageSize is the most threads Threads lists
	ConversationThreadsPageSize = 50

	// ConversationMessagesPageSize is the most messages Thread returns: the newest ones
	ConversationMessagesPageSize = 100

	// conversationUnreadScan is the most unread messages MarkRead clears in one request
	conversationUnreadScan = ConversationMaxPages * ConversationPageSize

	// ConversationMaxReplyRecipients is the most people a reply in the web view is sent to.  A reply goes to
	// everyone else in the thread, and a sender chooses who that is, so a larger group has to be answered
	// somewhere that shows the User who will get it.
	ConversationMaxReplyRecipients = 10

	// conversationWorkers is how many remote messages are fetched at the same time
	conversationWorkers = 8

	// conversationNameLookups is the most participants of one group thread looked up by address
	conversationNameLookups = 10

	// conversationReceivedTokenPrefix marks a message token that names a message someone else sent
	conversationReceivedTokenPrefix = "r_"
)

// NewConversation returns a Conversation service
func NewConversation() Conversation {
	return Conversation{groupChecks: newGroupChecks()}
}

// Refresh updates any stateful data that is cached inside this service.
func (service *Conversation) Refresh(factory *Factory) {

	service.activityService = factory.ActivityStream()
	service.contentService = factory.Content()
	service.notificationService = factory.Notification()
	service.objectService = factory.Object()
	service.pollService = factory.Poll()

	service.queryNotifications = service.notificationService.QueryByUserID
	service.querySent = service.objectService.QuerySentDirect
	service.loadObject = service.objectService.LoadByID

	service.loadRemote = func(userID primitive.ObjectID, address string, fresh bool) (streams.Document, error) {

		client := service.activityService.UserClient(userID)

		// RULE: A vote must count against the current poll, never a week-old cached copy.  Everything
		// else is for display, where an expired cached copy is fine and is refreshed in the background.
		if fresh {
			return client.Load(address, ascache.WithWriteOnly(), ascache.WithMinAge(time.Minute))
		}

		return client.Load(address, ascache.WithStaleAllowed())
	}

	service.ownVotes = service.pollService.OwnVotes
	service.castVote = service.pollService.VoteRemote
	service.markRead = service.notificationService.MarkRead

	service.appendLog = func(session data.Session, userID primitive.ObjectID) {
		appendConversationLog(session, factory.Queue(), factory.Host(), userID)
	}
}

// Close stops any background processes controlled by this service
func (service *Conversation) Close() {
	// Nothing to close
}

/******************************************
 * What a template reads
 ******************************************/

// ConversationParticipant is a person in a conversation.  Every field is plain text, never markup.
type ConversationParticipant struct {
	ActorURL string // Their profile address
	Name     string // Their display name, or empty
	Username string // Their handle, like "bob@server.social"
	IconURL  string // Their avatar, or empty
}

// Label returns the best name to show for the person
func (participant ConversationParticipant) Label() string {

	if participant.Name != "" {
		return participant.Name
	}

	if participant.Username != "" {
		return "@" + participant.Username
	}

	return participant.ActorURL
}

// ConversationThread is one row of the conversation list
type ConversationThread struct {
	ID           string                    // What names the thread in a URL or a form
	IsGroup      bool                      // TRUE when there is more than one other person
	Participants []ConversationParticipant // Everyone besides the signed-in User
	Title        string                    // Their names, plain text
	Snippet      string                    // The newest message as plain text, never markup
	Created      time.Time                 // When the newest message was sent
	Unread       bool                      // TRUE if any message in it has not been read
	LatestMine   bool                      // TRUE if the newest message is the signed-in User's own
}

// ConversationMessage is one message in a thread
type ConversationMessage struct {
	Token       string                  // Names this message in the actions that edit it or vote on its poll
	ObjectURL   string                  // The message's address
	Author      ConversationParticipant // Who wrote it
	Mine        bool                    // TRUE if the signed-in User wrote it, so it may be edited
	HTML        template.HTML           // The message, sanitized once here, so a template may print it as it is
	SpoilerText string                  // The content warning, plain text
	Text        string                  // The text as it was written, for the edit form.  Only on the User's own messages.
	Created     time.Time               // When it was sent
	Edited      time.Time               // When it was last edited, or the zero time
	Unread      bool                    // TRUE if it arrived and has not been read
	Poll        *model.PollView         // The poll, when the message is a Question, drawn for the signed-in User
}

// IsEdited returns TRUE if the message was edited after it was sent
func (message ConversationMessage) IsEdited() bool {
	return !message.Edited.IsZero()
}

// ConversationView is one thread with its messages, oldest first
type ConversationView struct {
	ConversationThread
	Messages []ConversationMessage
	CanReply bool  // FALSE when a reply would go to more than ConversationMaxReplyRecipients people.  Participants lists them.
	Cursor   int64 // When the newest message was saved, in milliseconds, for Changed to compare against
}

// ConversationChange answers a live refresh: whether a thread has a newer message than the page drew
type ConversationChange struct {
	Cursor  int64 // When the thread's newest message was saved, in milliseconds.  Zero when there is none.
	Changed bool  // TRUE when that is not the cursor the page was drawn with
}

// IsEmpty returns TRUE when there is no such thread.  A thread that belongs to someone else, one whose
// ID is not well formed, and one that never existed all look like this.
func (view ConversationView) IsEmpty() bool {
	return view.ID == ""
}

/******************************************
 * The list
 ******************************************/

// Threads lists the User's conversations, newest first, one per other person or group
func (service *Conversation) Threads(session data.Session, user *model.User, limit int) ([]ConversationThread, error) {

	const location = "service.Conversation.Threads"

	if user == nil || user.UserID.IsZero() {
		return []ConversationThread{}, nil
	}

	limit = max(1, min(limit, ConversationThreadsPageSize))

	groups, err := ScanReceived(session, user.UserID, service.queryNotifications, directMessageCriteria(), limit, ReceivedConversationKey)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying direct messages")
	}

	selfURL := user.ActivityPubURL()

	sent, err := ScanSent(session, user.UserID, service.querySent, sentMessageTypes, exp.All(), groups, limit, func(objects []model.Object) []SentMessage {
		return SentMessagesByConversation(objects, selfURL)
	})

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying sent messages")
	}

	groups = AddSentMessages(groups, sent, limit)

	result := make([]ConversationThread, 0, len(groups))

	for _, group := range groups {
		result = append(result, service.threadRow(group, user))
	}

	return result, nil
}

// sentMessageTypes are the kinds of object a direct message is: a Note, and a Question for a poll
var sentMessageTypes = []string{vocab.ObjectTypeNote, vocab.ActivityTypeQuestion}

// directMessageCriteria matches the direct messages whose text can be shown.  Encrypted ones cannot.
func directMessageCriteria() exp.Expression {
	return exp.Equal("type", model.NotificationTypeDirect).AndNotEqual("subtype", model.NotificationSubtypeMLS)
}

// threadRow describes one conversation for the list
func (service *Conversation) threadRow(group ConversationGroup, user *model.User) ConversationThread {

	selfURL := user.ActivityPubURL()
	members := groupMembers(group, selfURL)
	known := map[string]model.PersonLink{}

	if group.Latest.Actor.ProfileURL != "" {
		known[group.Latest.Actor.ProfileURL] = group.Latest.Actor
	}

	people := participantsOf(members, known)

	row := ConversationThread{
		ID:           ConversationIDFromKey(group.key()),
		IsGroup:      len(members) > 1,
		Participants: people,
		Title:        titleOf(people),
		Unread:       group.Unread,
	}

	if group.Sent != nil && group.Sent.Date >= group.LatestDate() {
		row.Snippet = plainText(streams.NewDocument(group.Sent.Note).Content())
		row.Created = time.UnixMilli(group.Sent.Date)
		row.LatestMine = true
		return row
	}

	row.Snippet = group.Latest.ObjectSummary
	row.Created = time.UnixMilli(group.Latest.CreateDate)
	return row
}

// groupMembers returns everyone in a conversation besides the User, from its newest message
func groupMembers(group ConversationGroup, selfURL string) []string {

	if group.Sent != nil && group.Sent.Date >= group.LatestDate() {
		return othersIn(streams.NewDocument(group.Sent.Note).Recipients(), selfURL)
	}

	return othersIn(append([]string{group.Latest.Actor.ProfileURL}, group.Latest.Participants...), selfURL)
}

// othersIn returns the addresses that are people, once each, without the User
func othersIn(addresses []string, selfURL string) []string {

	result := make([]string, 0, len(addresses))

	for _, address := range addresses {
		if (address != "") && (address != selfURL) && !isBroadcastAddress(address) && !slices.Contains(result, address) {
			result = append(result, address)
		}
	}

	return result
}

// participantsOf describes each address, using what is known about the person and otherwise the address itself
func participantsOf(addresses []string, known map[string]model.PersonLink) []ConversationParticipant {

	result := make([]ConversationParticipant, 0, len(addresses))

	for _, address := range addresses {
		result = append(result, participantFor(address, known[address]))
	}

	return result
}

// participantFor describes one person.  The text of a remote person's name is stripped of markup here.
func participantFor(address string, person model.PersonLink) ConversationParticipant {

	result := ConversationParticipant{
		ActorURL: address,
		Name:     plainText(person.Name),
		Username: strings.TrimPrefix(plainText(person.Username), "@"),
		IconURL:  safeURL(person.IconURL),
	}

	if result.Username == "" {
		result.Username = handleFromAddress(address)
	}

	return result
}

// handleFromAddress makes a handle like "bob@server.social" out of a profile address, for a person we
// know nothing else about
func handleFromAddress(address string) string {

	parsed, err := url.Parse(address)

	if err != nil || parsed.Host == "" {
		return ""
	}

	name := strings.TrimPrefix(parsed.Path[strings.LastIndex(parsed.Path, "/")+1:], "@")

	if name == "" {
		return ""
	}

	return name + "@" + parsed.Host
}

// titleOf joins the names of the people in a conversation: all of them for a few, and a count for many
func titleOf(people []ConversationParticipant) string {

	const shown = 3

	labels := make([]string, 0, shown)

	for index := 0; index < len(people) && index < shown; index++ {
		labels = append(labels, people[index].Label())
	}

	title := strings.Join(labels, ", ")

	if len(people) > shown {
		title += fmt.Sprintf(" and %d more", len(people)-shown)
	}

	return title
}

// safeURL returns an address only when it is a web address, so a template never prints a "javascript:" one
func safeURL(address string) string {

	parsed, err := url.Parse(address)

	if err != nil || ((parsed.Scheme != "https") && (parsed.Scheme != "http")) || parsed.Host == "" {
		return ""
	}

	return address
}

/******************************************
 * One thread
 ******************************************/

// threadSource is everything the User has in one conversation, newest first
type threadSource struct {
	key      string
	received []model.Notification
	sent     []model.Object
}

// member is one entry of a thread, either received or sent
type member struct {
	date         int64
	notification *model.Notification
	object       *model.Object
}

// threadCriteria narrows the User's direct messages to the ones that can belong to a conversation.  A
// one-person thread only has that person's messages; a group's senders can be anyone in it, so a group is
// told apart by its key afterwards.
func threadCriteria(key string) exp.Expression {

	criteria := directMessageCriteria()

	if !strings.HasPrefix(key, ConversationGroupPrefix) {
		criteria = criteria.AndEqual("actor.profileUrl", key)
	}

	return criteria
}

// loadSource reads the newest `limit` messages of the User's own that belong to one conversation, reading
// only as far back as that takes.  It is the only place a thread is loaded, and every query in it names the
// User.  A thread ID that is not well formed, or that matches none of the User's messages, is not found.
func (service *Conversation) loadSource(session data.Session, user *model.User, threadID string, limit int) (threadSource, error) {

	const location = "service.Conversation.loadSource"

	key, ok := ConversationKeyFromID(threadID)

	if !ok || user == nil || user.UserID.IsZero() {
		return threadSource{}, derp.NotFound(location, "Conversation not found")
	}

	selfURL := user.ActivityPubURL()

	received, err := firstMatching(
		func(visit func([]model.Notification) bool) error {
			return scanNotifications(session, user.UserID, service.queryNotifications, threadCriteria(key), visit)
		},
		func(notification model.Notification) bool { return ReceivedConversationKey(notification) == key },
		limit,
	)

	if err != nil {
		return threadSource{}, derp.Wrap(err, location, "Querying direct messages")
	}

	// A message sent to one person is addressed to them, which narrows the read.  A group is told apart by its key.
	sentCriteria := exp.Expression(exp.All())

	if !strings.HasPrefix(key, ConversationGroupPrefix) {
		sentCriteria = exp.Equal("permissions", key)
	}

	sent, err := firstMatching(
		func(visit func([]model.Object) bool) error {
			return scanSent(session, user.UserID, service.querySent, sentMessageTypes, sentCriteria, visit)
		},
		func(object model.Object) bool { return SentConversationKey(object.Permissions, selfURL) == key },
		limit,
	)

	if err != nil {
		return threadSource{}, derp.Wrap(err, location, "Querying sent messages")
	}

	if len(received) == 0 && len(sent) == 0 {
		return threadSource{}, derp.NotFound(location, "Conversation not found")
	}

	return threadSource{key: key, received: received, sent: sent}, nil
}

// members merges a thread's received and sent messages, newest first
func (source threadSource) members() []member {

	result := make([]member, 0, len(source.received)+len(source.sent))

	for index := range source.received {
		result = append(result, member{date: source.received[index].CreateDate, notification: &source.received[index]})
	}

	for index := range source.sent {
		result = append(result, member{date: source.sent[index].CreateDate, object: &source.sent[index]})
	}

	slices.SortStableFunc(result, func(a member, b member) int {
		return int(b.date - a.date)
	})

	return result
}

// Thread returns one conversation with its newest messages, oldest first.  A thread ID that is not
// well formed or does not belong to the User gives an empty view, exactly as an empty thread does.
func (service *Conversation) Thread(session data.Session, user *model.User, threadID string) (ConversationView, error) {

	const location = "service.Conversation.Thread"

	source, err := service.loadSource(session, user, threadID, ConversationMessagesPageSize)

	if derp.IsNotFound(err) {
		return ConversationView{}, nil
	}

	if err != nil {
		return ConversationView{}, derp.Wrap(err, location, "Loading conversation")
	}

	selfURL := user.ActivityPubURL()
	entries := source.members()

	if len(entries) > ConversationMessagesPageSize {
		entries = entries[:ConversationMessagesPageSize]
	}

	// People we already know from what they sent
	known := map[string]model.PersonLink{}

	for _, notification := range source.received {
		if _, found := known[notification.Actor.ProfileURL]; !found {
			known[notification.Actor.ProfileURL] = notification.Actor
		}
	}

	group := ConversationGroup{Key: source.key}

	if len(source.received) > 0 {
		group.Latest = source.received[0]
	}

	if len(source.sent) > 0 {
		group.Sent = &SentMessage{Key: source.key, Date: source.sent[0].CreateDate, Note: source.sent[0].Value}
	}

	members := groupMembers(group, selfURL)

	// A group member who never wrote to the User is known by address alone, so ask the cache who they are
	for _, address := range members[:min(len(members), conversationNameLookups)] {
		if _, found := known[address]; !found && len(members) > 1 {
			known[address] = service.lookupActor(user.UserID, address)
		}
	}

	messages := service.messages(session, user, entries, known)

	row := ConversationThread{
		ID:           ConversationIDFromKey(source.key),
		IsGroup:      len(members) > 1,
		Participants: participantsOf(members, known),
		Unread:       false,
	}

	row.Title = titleOf(row.Participants)

	for _, message := range messages {
		row.Unread = row.Unread || message.Unread
	}

	if length := len(messages); length > 0 {
		row.Created = messages[length-1].Created
		row.LatestMine = messages[length-1].Mine
		row.Snippet = plainText(string(messages[length-1].HTML))
	}

	return ConversationView{ConversationThread: row, Messages: messages, CanReply: len(members) <= ConversationMaxReplyRecipients, Cursor: entries[0].date}, nil
}

// Changed reports whether a thread has a newer message than the one the page was drawn with, which it tells
// by the page's cursor.  It only needs the thread's newest message of the User's own.  A one-person thread is
// narrowed in the database, so that is one small read.  A group thread is not, so its newest dates are
// remembered for a while and each call reads only the messages that arrived since the last one.  It says
// nothing about a thread that is not the User's: that answers as an empty one does.
func (service *Conversation) Changed(session data.Session, user *model.User, threadID string, cursor int64) (ConversationChange, error) {

	const location = "service.Conversation.Changed"

	key, ok := ConversationKeyFromID(threadID)

	if !ok || user == nil || user.UserID.IsZero() {
		return ConversationChange{}, nil
	}

	if strings.HasPrefix(key, ConversationGroupPrefix) {

		latest, err := service.latestInGroup(session, user, key)

		if err != nil {
			return ConversationChange{}, derp.Wrap(err, location, "Checking group conversation")
		}

		if latest == 0 {
			return ConversationChange{}, nil
		}

		return ConversationChange{Cursor: latest, Changed: latest != cursor}, nil
	}

	source, err := service.loadSource(session, user, threadID, 1)

	if derp.IsNotFound(err) {
		return ConversationChange{}, nil
	}

	if err != nil {
		return ConversationChange{}, derp.Wrap(err, location, "Loading conversation")
	}

	latest := source.members()[0].date
	return ConversationChange{Cursor: latest, Changed: latest != cursor}, nil
}

// latestInGroup returns the date of the newest message of a group thread, or zero if the User has none in it.
// Within groupCheckLifetime it only reads what is as new as the last read went, and otherwise it reads from the top.
func (service *Conversation) latestInGroup(session data.Session, user *model.User, key string) (int64, error) {

	name := user.UserID.Hex() + "|" + key
	now := time.Now()

	// A thread that was empty a moment ago is taken as still empty, so a made-up ID costs one full read, not one per request
	if service.groupChecks.isMissing(name, now) {
		return 0, nil
	}

	check, _ := service.groupChecks.get(name, now)
	selfURL := user.ActivityPubURL()

	received, receivedTop, err := newestMatch(
		func(visit func([]model.Notification) bool) error {
			return scanNotifications(session, user.UserID, service.queryNotifications, since(threadCriteria(key), check.receivedSeen), visit)
		},
		func(notification model.Notification) bool { return ReceivedConversationKey(notification) == key },
		func(notification model.Notification) int64 { return notification.CreateDate },
	)

	if err != nil {
		return 0, derp.Wrap(err, "service.Conversation.latestInGroup", "Querying direct messages")
	}

	sent, sentTop, err := newestMatch(
		func(visit func([]model.Object) bool) error {
			return scanSent(session, user.UserID, service.querySent, sentMessageTypes, since(exp.All(), check.sentSeen), visit)
		},
		func(object model.Object) bool { return SentConversationKey(object.Permissions, selfURL) == key },
		func(object model.Object) int64 { return object.CreateDate },
	)

	if err != nil {
		return 0, derp.Wrap(err, "service.Conversation.latestInGroup", "Querying sent messages")
	}

	// Nothing as new as the last read means the last answer still stands
	check.received = max(check.received, received)
	check.sent = max(check.sent, sent)

	latest := max(check.received, check.sent)

	// A thread with no messages is remembered as missing for a few seconds, in a table of its own
	if latest == 0 {
		service.groupChecks.markMissing(name, now)
		return 0, nil
	}

	if receivedTop > 0 {
		check.receivedSeen = receivedTop
	}

	if sentTop > 0 {
		check.sentSeen = sentTop
	}

	if check.at.IsZero() {
		check.at = now
	}

	service.groupChecks.set(name, check)
	return latest, nil
}

// lookupActor reads who an address is from the cache, which is enough to show a name and an avatar.  A
// person who cannot be read is shown by address.
func (service *Conversation) lookupActor(userID primitive.ObjectID, address string) model.PersonLink {

	if service.loadRemote == nil {
		return model.PersonLink{ProfileURL: address}
	}

	actor, err := service.loadRemote(userID, address, false)

	if err != nil {
		return model.PersonLink{ProfileURL: address}
	}

	result := model.PersonLink{
		ProfileURL: address,
		Name:       actor.Name(),
		Username:   actor.PreferredUsername(),
	}

	if icon := actor.Icon(); !icon.IsNil() {
		result.IconURL = icon.Href()
	}

	if host := hostOf(address); (result.Username != "") && (host != "") {
		result.Username += "@" + host
	}

	return result
}

// hostOf returns the host of an address
func hostOf(address string) string {

	parsed, err := url.Parse(address)

	if err != nil {
		return ""
	}

	return parsed.Host
}

// messages draws a thread's entries (newest first) as messages, oldest first.  The messages other people
// sent are fetched from their servers, several at a time.
func (service *Conversation) messages(session data.Session, user *model.User, entries []member, known map[string]model.PersonLink) []ConversationMessage {

	documents := make([]streams.Document, len(entries))

	for index := range documents {
		documents[index] = streams.NilDocument()
	}

	wait := sync.WaitGroup{}
	slots := make(chan struct{}, conversationWorkers)

	for index, entry := range entries {

		if entry.notification == nil || service.loadRemote == nil {
			continue
		}

		wait.Add(1)
		slots <- struct{}{}

		go func(index int, address string) {

			defer func() {
				<-slots
				wait.Done()

				if recovered := recover(); recovered != nil {
					derp.Report(derp.Internal("service.Conversation.messages", "Recovered while loading a message", recovered))
				}
			}()

			// A message that cannot be fetched is drawn from what the notification saved
			if document, err := service.loadRemote(user.UserID, address, false); err == nil {
				documents[index] = document
			}
		}(index, entry.notification.ObjectURL)
	}

	wait.Wait()

	// The User's own ballots on every poll in the thread, with one query
	pollURLs := make([]string, 0)

	for index, entry := range entries {

		document := documents[index]

		if entry.object != nil {
			document = streams.NewDocument(entry.object.Value)
		}

		if document.Type() == vocab.ActivityTypeQuestion && document.ID() != "" {
			pollURLs = append(pollURLs, document.ID())
		}
	}

	ballots := map[string]model.PollVote{}

	if len(pollURLs) > 0 && service.ownVotes != nil {
		ballots = service.ownVotes(session, user.UserID, pollURLs)
	}

	result := make([]ConversationMessage, 0, len(entries))
	self := ConversationParticipant{
		ActorURL: user.ActivityPubURL(),
		Name:     plainText(user.DisplayName),
		Username: user.Username,
		IconURL:  safeURL(user.ActivityPubIconURL()),
	}

	now := time.Now()

	// Entries are newest first, a thread reads oldest first
	for index := len(entries) - 1; index >= 0; index-- {

		entry := entries[index]
		var message ConversationMessage

		if entry.object != nil {
			message = service.sentMessage(entry.object, self, ballots, now)
		} else {
			message = service.receivedMessage(entry.notification, documents[index], known, ballots, now)
		}

		result = append(result, message)
	}

	return result
}

// sentMessage draws one of the User's own messages
func (service *Conversation) sentMessage(object *model.Object, self ConversationParticipant, ballots map[string]model.PollVote, now time.Time) ConversationMessage {

	document := streams.NewDocument(object.Value)

	message := ConversationMessage{
		Token:       object.ObjectID.Hex(),
		ObjectURL:   document.ID(),
		Author:      self,
		Mine:        true,
		HTML:        sanitizedHTML(document.Content()),
		SpoilerText: plainTextOf(document.Summary()),
		Text:        DirectSourceText(document.Content()),
		Created:     time.UnixMilli(object.CreateDate),
		Edited:      editedTime(document, time.UnixMilli(object.CreateDate)),
	}

	if poll, ok := model.ParseRemotePoll(document); ok {
		view := model.NewRemotePollView(poll, object.Value.GetBool(model.PropertyPollHideTotals), true, true, ballots[poll.URL].Choices, now)
		message.Poll = &view
	}

	return message
}

// receivedMessage draws a message someone else sent.  When the message could not be fetched, it is
// drawn from the plain-text summary the notification kept.
func (service *Conversation) receivedMessage(notification *model.Notification, document streams.Document, known map[string]model.PersonLink, ballots map[string]model.PollVote, now time.Time) ConversationMessage {

	created := time.UnixMilli(notification.CreateDate)

	message := ConversationMessage{
		Token:     conversationReceivedTokenPrefix + base64.RawURLEncoding.EncodeToString([]byte(notification.ObjectURL)),
		ObjectURL: notification.ObjectURL,
		Author:    participantFor(notification.Actor.ProfileURL, known[notification.Actor.ProfileURL]),
		Created:   created,
		Unread:    notification.NotRead(),
	}

	// RULE: the body is drawn under the notification's sender, so a fetched document that names a
	// different author is not trusted.  The saved summary is drawn instead.
	if author := document.AttributedTo().ID(); (author != "") && (strings.TrimRight(author, "/") != strings.TrimRight(notification.Actor.ProfileURL, "/")) {
		document = streams.NilDocument()
	}

	if document.IsNil() {
		message.HTML = template.HTML("<p>" + html.EscapeString(notification.ObjectSummary) + "</p>") // #nosec G203 -- the summary is plain text and is escaped here
		return message
	}

	message.HTML = sanitizedHTML(document.Content())
	message.SpoilerText = plainTextOf(document.Summary())
	message.Edited = editedTime(document, created)

	if published := document.Published(); !published.IsZero() {
		message.Created = published
	}

	if poll, ok := model.ParseRemotePoll(document); ok {
		view := model.NewRemotePollView(poll, false, false, true, ballots[poll.URL].Choices, now)
		message.Poll = &view
	}

	return message
}

// sanitizedHTML is the one way a message's body reaches a template as trusted markup: it has been
// through the same sanitizer as every status and notification
func sanitizedHTML(value string) template.HTML {
	return template.HTML(markdown.Sanitize(value)) // #nosec G203 -- sanitized by the same policy as converted Markdown
}

// editedTime returns when a message was last edited, or the zero time when it never was
func editedTime(document streams.Document, created time.Time) time.Time {

	updated := document.Updated()

	if updated.IsZero() || !updated.After(created) {
		return time.Time{}
	}

	return updated
}

// plainTextOf strips markup from a value taken from another server and keeps all of what is left as text
func plainTextOf(value string) string {
	return html.UnescapeString(convert.SanitizeText(value))
}

/******************************************
 * Message tokens
 ******************************************/

// ownMessageID reads a token that names one of the User's own messages
func ownMessageID(token string) (primitive.ObjectID, bool) {

	if strings.HasPrefix(token, conversationReceivedTokenPrefix) {
		return primitive.NilObjectID, false
	}

	objectID, err := primitive.ObjectIDFromHex(token)
	return objectID, err == nil
}

// receivedMessageURL reads a token that names a message someone else sent
func receivedMessageURL(token string) (string, bool) {

	encoded, found := strings.CutPrefix(token, conversationReceivedTokenPrefix)

	if !found {
		return "", false
	}

	raw, err := base64.RawURLEncoding.DecodeString(encoded)

	if err != nil || len(raw) == 0 {
		return "", false
	}

	return string(raw), true
}

/******************************************
 * Writing
 ******************************************/

// checkMessageText applies the Mastodon API's posting limits to a message: text is required, and the text
// and the content warning together fit in StatusMaxCharacters
func checkMessageText(text string, spoilerText string, textRequired bool) error {

	const location = "service.Conversation.checkMessageText"

	if textRequired && strings.TrimSpace(text) == "" {
		return derp.BadRequest(location, "Text can't be blank", derp.WithCode(http.StatusUnprocessableEntity))
	}

	if utf8.RuneCountInString(text)+utf8.RuneCountInString(spoilerText) > model.StatusMaxCharacters {
		return derp.BadRequest(location, fmt.Sprintf("A message may hold up to %d characters", model.StatusMaxCharacters), derp.WithCode(http.StatusUnprocessableEntity))
	}

	return nil
}

// Send writes a reply in a thread.  It goes to the thread's participants, which are read from the User's
// own messages in it and never from the request, and is addressed and delivered exactly as a direct message
// sent through the Mastodon API is.
func (service *Conversation) Send(session data.Session, user *model.User, threadID string, text string, spoilerText string) error {

	const location = "service.Conversation.Send"

	text = strings.TrimSpace(text)
	spoilerText = strings.TrimSpace(spoilerText)

	if err := checkMessageText(text, spoilerText, true); err != nil {
		return err
	}

	// Only the newest message is needed: the reply answers it, and the recipients come from it
	source, err := service.loadSource(session, user, threadID, 1)

	if err != nil {
		return derp.Wrap(err, location, "Loading conversation", derp.WithNotFound())
	}

	entries := source.members()
	group := ConversationGroup{Key: source.key}

	if len(source.received) > 0 {
		group.Latest = source.received[0]
	}

	if len(source.sent) > 0 {
		group.Sent = &SentMessage{Key: source.key, Date: source.sent[0].CreateDate, Note: source.sent[0].Value}
	}

	recipients := groupMembers(group, user.ActivityPubURL())

	if len(recipients) == 0 {
		return derp.NotFound(location, "Conversation not found")
	}

	// RULE: The sender of a message picks who else is in its thread, so a reply to a big group is not sent from here
	if len(recipients) > ConversationMaxReplyRecipients {
		return derp.BadRequest(location, fmt.Sprintf("A reply from here goes to up to %d people", ConversationMaxReplyRecipients), derp.WithCode(http.StatusUnprocessableEntity))
	}

	// The reply answers the newest message, which keeps it in the same thread on other servers
	inReplyTo := ""

	if entry := entries[0]; entry.notification != nil {
		inReplyTo = entry.notification.ObjectURL
	} else if entry.object != nil {
		inReplyTo = streams.NewDocument(entry.object.Value).ID()
	}

	known := map[string]model.PersonLink{}

	for _, notification := range source.received {
		known[notification.Actor.ProfileURL] = notification.Actor
	}

	tags := make([]any, 0, len(recipients))

	for _, recipient := range recipients {

		tag := model.NewTag(vocab.LinkTypeMention, mentionName(participantFor(recipient, known[recipient])))
		tag.Href = recipient
		tags = append(tags, tag.JSONLD("", ""))
	}

	content := service.contentService.New(model.ContentFormatText, text)
	activity := NewDirectActivity(user.ActivityPubURL(), content.HTML, spoilerText, inReplyTo, tags, recipients, model.DirectMessageConsentSignals(user))

	if _, _, err := service.objectService.CreateAddressed(session, user.UserID, activity); err != nil {
		return derp.Wrap(err, location, "Sending message")
	}

	return nil
}

// mentionName returns the bare handle a Mention tag names a person by
func mentionName(person ConversationParticipant) string {

	if strings.Contains(person.Username, "@") {
		return person.Username
	}

	if handle := handleFromAddress(person.ActorURL); handle != "" {
		return handle
	}

	return person.Username
}

// Edit changes the text and content warning of one of the User's own messages.  Only its author can,
// because the message is loaded by the User's ID; the recipients, tags and any poll stay as they were sent;
// and the Update goes to the message's own participants.
func (service *Conversation) Edit(session data.Session, user *model.User, token string, text string, spoilerText string) error {

	const location = "service.Conversation.Edit"

	objectID, ok := ownMessageID(token)

	if !ok || user == nil || user.UserID.IsZero() {
		return derp.NotFound(location, "Message not found")
	}

	text = strings.TrimSpace(text)
	spoilerText = strings.TrimSpace(spoilerText)

	message := model.NewObject()

	if err := service.loadObject(session, user.UserID, objectID, &message); err != nil {
		return derp.Wrap(err, location, "Loading message")
	}

	document := streams.NewDocument(message.Value)

	// RULE: Only a message that belongs to a conversation is edited here: a direct Note or Question that
	// names someone besides the User, and nothing addressed to the public or to followers
	if SentConversationKey(message.Permissions, user.ActivityPubURL()) == "" || !slices.Contains(sentMessageTypes, document.Type()) {
		return derp.NotFound(location, "Message not found")
	}

	// RULE: A poll's text may be edited, but a poll has nothing to say without its question, as in the API
	_, isPoll := model.ParseRemotePoll(document)

	if err := checkMessageText(text, spoilerText, !isPoll); err != nil {
		return err
	}

	// The text is rendered as a new message's is, and its @mentions are linked from the tags it was sent with
	content := service.contentService.New(model.ContentFormatText, text)
	contentHTML := mentionlinks.Mark(content.HTML, mentionlinks.ForDocument(document))

	if _, err := service.objectService.EditAddressed(session, &message, NewDirectNoteEdit(contentHTML, spoilerText, time.Now())); err != nil {
		return derp.Wrap(err, location, "Editing message")
	}

	return nil
}

// Vote casts the User's ballot on a poll in a message someone else sent.  The message must be one of the
// User's own received direct messages, and the poll is voted on through the same path as the Mastodon API.
func (service *Conversation) Vote(session data.Session, user *model.User, token string, choices []int) error {

	const location = "service.Conversation.Vote"

	messageURL, ok := receivedMessageURL(token)

	if !ok || user == nil || user.UserID.IsZero() {
		return derp.NotFound(location, "Message not found")
	}

	// RULE: Only a poll the User was sent is voted on, which the User's own notification proves
	criteria := directMessageCriteria().AndEqual("objectUrl", messageURL)
	notifications, err := service.queryNotifications(session, user.UserID, criteria, option.MaxRows(1))

	if err != nil {
		return derp.Wrap(err, location, "Checking message")
	}

	if len(notifications) == 0 {
		return derp.NotFound(location, "Message not found")
	}

	question, err := service.loadRemote(user.UserID, notifications[0].ObjectURL, true)

	if err != nil {
		return derp.NotFound(location, "Message not found")
	}

	return service.castVote(session, user, question, choices)
}

// MarkRead marks every message the User received in a thread as read.  That includes unread messages older
// than the ones the page shows (up to conversationUnreadScan of them): opening a thread counts as seeing all
// of it, and the thread would stay unread in the list for as long as any one message in it was.
func (service *Conversation) MarkRead(session data.Session, user *model.User, threadID string) error {

	const location = "service.Conversation.MarkRead"

	key, ok := ConversationKeyFromID(threadID)

	if !ok || user == nil || user.UserID.IsZero() {
		return derp.NotFound(location, "Conversation not found")
	}

	// The database only returns unread rows, so a thread with nothing unread costs one read.  Every query
	// names the User, so this cannot reach anyone else's messages.
	unread := threadCriteria(key).AndEqual("readDate", int64(math.MaxInt64))

	messages, err := firstMatching(
		func(visit func([]model.Notification) bool) error {
			return scanNotifications(session, user.UserID, service.queryNotifications, unread, visit)
		},
		func(notification model.Notification) bool { return ReceivedConversationKey(notification) == key },
		conversationUnreadScan,
	)

	if err != nil {
		return derp.Wrap(err, location, "Finding unread messages")
	}

	// With nothing unread to clear, reading the thread is what tells a missing one from a fully read one
	if len(messages) == 0 {

		if _, err := service.loadSource(session, user, threadID, 1); err != nil {
			return derp.Wrap(err, location, "Loading conversation", derp.WithNotFound())
		}

		return nil
	}

	// One update for the whole thread, limited to this User's own unread rows
	ids := make([]primitive.ObjectID, 0, len(messages))

	for index := range messages {
		if !messages[index].IsRead() {
			ids = append(ids, messages[index].NotificationID)
		}
	}

	if len(ids) == 0 {
		return nil
	}

	if err := service.markRead(session, user.UserID, ids, time.Now().Unix()); err != nil {
		return derp.Wrap(err, location, "Marking messages read")
	}

	// The User's other tabs and devices drop the unread mark
	service.appendLog(session, user.UserID)

	return nil
}
