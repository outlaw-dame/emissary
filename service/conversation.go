package service

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"math"
	"net/url"
	"slices"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A conversation is the signed-in User's direct messages with one person, or with one set of people
// (a group message).  The Mastodon API lists them one per sender, and the web conversation view lists
// them one per set of participants, and both build on the helpers in this file so a conversation's ID,
// its unread state, and its order mean the same thing on both.

const (
	// ConversationIDPrefix marks a one-person conversation's ID, which packs in the other person's profile address
	ConversationIDPrefix = "c_"

	// ConversationGroupPrefix marks a group conversation's ID, which is a digest of its participants' addresses
	ConversationGroupPrefix = "g_"

	// ConversationPageSize is how many rows one database read returns while scanning a User's messages
	ConversationPageSize = 100

	// ConversationMaxPages is the most reads one scan makes, so the cost of a very long inbox is bounded
	// (ConversationMaxPages * ConversationPageSize rows) while no conversation is cut off at a fixed count
	ConversationMaxPages = 50
)

// groupKeyLength is how many hex digits of a group's digest make up its ID
const groupKeyLength = 32

// ConversationGroup is the signed-in User's direct messages with one person (or group): the latest one
// they received, and the latest one they sent when that is newer.
type ConversationGroup struct {
	Key      string // What the messages share: the other person's profile address, or a group's digest.  Empty means ActorURL.
	ActorURL string
	Latest   model.Notification
	Sent     *SentMessage
	Unread   bool
}

// SentMessage is a direct message the signed-in User sent
type SentMessage struct {
	Key          string // The conversation it belongs to.  Empty means RecipientURL.
	RecipientURL string
	Date         int64
	Note         mapof.Any
}

// key returns the conversation this group stands for
func (group ConversationGroup) key() string {

	if group.Key != "" {
		return group.Key
	}

	return group.ActorURL
}

// key returns the conversation this message belongs to
func (message SentMessage) key() string {

	if message.Key != "" {
		return message.Key
	}

	return message.RecipientURL
}

// LatestDate returns when the conversation's newest message, received or sent, was created
func (group ConversationGroup) LatestDate() int64 {

	if group.Sent != nil && group.Sent.Date > group.Latest.CreateDate {
		return group.Sent.Date
	}

	return group.Latest.CreateDate
}

// EncodeConversationID turns the other person's profile address into a conversation ID.
func EncodeConversationID(actorURL string) string {
	return ConversationIDPrefix + base64.RawURLEncoding.EncodeToString([]byte(actorURL))
}

// DecodeConversationID reverses EncodeConversationID, reporting false for anything else.
func DecodeConversationID(id string) (string, bool) {

	encoded, found := strings.CutPrefix(id, ConversationIDPrefix)

	if !found {
		return "", false
	}

	raw, err := base64.RawURLEncoding.DecodeString(encoded)

	if err != nil || len(raw) == 0 {
		return "", false
	}

	return string(raw), true
}

// ConversationKey returns what the messages of one conversation share, given everyone in it besides the
// signed-in User: the person's profile address when there is just one, and a digest of the sorted
// addresses for a group.  It is empty when there is no one to talk to.
func ConversationKey(participants []string) string {

	people := make([]string, 0, len(participants))

	for _, participant := range participants {
		if (participant != "") && !slices.Contains(people, participant) {
			people = append(people, participant)
		}
	}

	switch len(people) {

	case 0:
		return ""

	case 1:
		return people[0]
	}

	slices.Sort(people)
	digest := sha256.Sum256([]byte(strings.Join(people, "\n")))
	return ConversationGroupPrefix + hex.EncodeToString(digest[:])[:groupKeyLength]
}

// ConversationIDFromKey returns the ID a conversation is known by in a URL or a form
func ConversationIDFromKey(key string) string {

	if strings.HasPrefix(key, ConversationGroupPrefix) {
		return key
	}

	return EncodeConversationID(key)
}

// ConversationKeyFromID reverses ConversationIDFromKey, reporting false for an ID that is neither a
// well-formed one-person ID (a web address) nor a group digest.  The key it returns only selects among
// the signed-in User's own messages, so a made-up one finds nothing.
func ConversationKeyFromID(id string) (string, bool) {

	if digest, found := strings.CutPrefix(id, ConversationGroupPrefix); found {

		if len(digest) != groupKeyLength {
			return "", false
		}

		for _, character := range digest {
			if !strings.ContainsRune("0123456789abcdef", character) {
				return "", false
			}
		}

		return id, true
	}

	actorURL, ok := DecodeConversationID(id)

	if !ok {
		return "", false
	}

	parsed, err := url.Parse(actorURL)

	if err != nil || (parsed.Host == "") || ((parsed.Scheme != "https") && (parsed.Scheme != "http")) {
		return "", false
	}

	return actorURL, true
}

// ReceivedConversationKey returns the conversation a received direct message belongs to: its sender
// and everyone else it was addressed to.  A message with no recorded participants is the sender's alone.
func ReceivedConversationKey(message model.Notification) string {
	return ConversationKey(append([]string{message.Actor.ProfileURL}, message.Participants...))
}

// SentConversationKey returns the conversation a message the User sent belongs to: everyone it was
// addressed to, besides the User.  It is empty for a message that names no one else, or that names a
// public or followers audience, which is not a direct message.
func SentConversationKey(recipients []string, selfURL string) string {

	others := make([]string, 0, len(recipients))

	for _, recipient := range recipients {

		if isBroadcastAddress(recipient) {
			return ""
		}

		if recipient != selfURL {
			others = append(others, recipient)
		}
	}

	return ConversationKey(others)
}

// isBroadcastAddress returns TRUE for the public collection and for a followers collection, which are
// audiences rather than people
func isBroadcastAddress(recipient string) bool {

	switch recipient {
	case vocab.NamespacePublic, vocab.NamespaceASPublic, vocab.NamespaceActivityStreamsPublic:
		return true
	}

	return isFollowersAddress(recipient)
}

// GroupConversationsBy gathers direct messages (newest first) into one conversation per key, which `keyOf`
// chooses, ordered by each conversation's latest message and stopping at limit.  A conversation is unread if
// any of its messages is.  A message whose key is empty belongs to none and is skipped.
func GroupConversationsBy(messages []model.Notification, limit int, keyOf func(model.Notification) string) []ConversationGroup {

	result := []ConversationGroup{}
	index := map[string]int{}

	for _, message := range messages {

		key := keyOf(message)

		if key == "" {
			continue
		}

		position, found := index[key]

		if !found {

			if len(result) >= limit {
				continue
			}

			index[key] = len(result)
			result = append(result, ConversationGroup{Key: key, ActorURL: message.Actor.ProfileURL, Latest: message})
			position = len(result) - 1
		}

		if message.NotRead() {
			result[position].Unread = true
		}
	}

	return result
}

// AddSentMessages merges the User's sent direct messages (newest first) into the received conversations,
// adding one for a person only messaged while there is room, and orders them newest first
func AddSentMessages(groups []ConversationGroup, sent []SentMessage, limit int) []ConversationGroup {

	index := make(map[string]int, len(groups))

	for position, group := range groups {
		index[group.key()] = position
	}

	for _, message := range sent {

		key := message.key()
		position, found := index[key]

		if !found {

			if len(groups) >= limit {
				continue
			}

			index[key] = len(groups)
			groups = append(groups, ConversationGroup{Key: message.Key, ActorURL: message.RecipientURL, Sent: &message})
			continue
		}

		// Only the newest sent message can stand for the conversation
		if groups[position].Sent == nil && message.Date > groups[position].Latest.CreateDate {
			groups[position].Sent = &message
		}
	}

	slices.SortStableFunc(groups, func(a ConversationGroup, b ConversationGroup) int {
		return cmp.Compare(b.LatestDate(), a.LatestDate())
	})

	return groups
}

// SentTo returns the sent messages addressed to one person
func SentTo(sent []SentMessage, recipientURL string) []SentMessage {

	result := make([]SentMessage, 0)

	for _, message := range sent {
		if message.RecipientURL == recipientURL {
			result = append(result, message)
		}
	}

	return result
}

// QuerySentDirect returns one page of the User's newest messages of the named types (a Note, and a Question
// for a poll), newest first.  `criteria` narrows the page, which is how a scan asks for what is older than
// the page before.  The query is always scoped to the User, so no one else's message is read.
func (service *Object) QuerySentDirect(session data.Session, userID primitive.ObjectID, types []string, criteria exp.Expression, limit int) ([]model.Object, error) {

	const location = "service.Object.QuerySentDirect"

	if userID.IsZero() {
		return nil, derp.BadRequest(location, "A User is required")
	}

	criteria = exp.Equal("userId", userID).And(exp.In("value.type", types)).And(criteria)
	objects, err := service.Range(session, criteria, option.SortDesc("createDate"), option.MaxRows(int64(limit)))

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying sent messages")
	}

	result := make([]model.Object, 0)

	for object := range objects {
		result = append(result, object)
	}

	return result, nil
}

// SentMessagesByRecipient lists the direct messages a User sent (newest first), once for each person
// they were sent to, which is how the Mastodon API lists a conversation: one per person.
func SentMessagesByRecipient(objects []model.Object) []SentMessage {

	result := make([]SentMessage, 0, len(objects))

	for _, object := range objects {
		for _, recipient := range object.Permissions {
			result = append(result, SentMessage{RecipientURL: recipient, Date: object.CreateDate, Note: object.Value})
		}
	}

	return result
}

// SentMessagesByConversation lists the direct messages a User sent (newest first), once each, keyed by
// everyone they were sent to, so a group message stays in its group.  A message that is not addressed
// to anyone else, or that has a public or followers audience, is not a conversation and is left out.
func SentMessagesByConversation(objects []model.Object, selfURL string) []SentMessage {

	result := make([]SentMessage, 0, len(objects))

	for _, object := range objects {

		key := SentConversationKey(object.Permissions, selfURL)

		if key == "" {
			continue
		}

		result = append(result, SentMessage{Key: key, RecipientURL: key, Date: object.CreateDate, Note: object.Value})
	}

	return result
}

/******************************************
 * Scanning a User's messages
 ******************************************/

// NotificationQuery reads a User's Notifications that match the criteria, newest first.  The User's ID is
// part of every query, so it can only ever return that User's rows.
type NotificationQuery func(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.Notification, error)

// SentQuery reads one page of a User's sent messages of the named types, newest first
type SentQuery func(session data.Session, userID primitive.ObjectID, types []string, criteria exp.Expression, limit int) ([]model.Object, error)

// scanNewestFirst reads rows newest first, one page at a time, and hands each page to `visit` until it
// answers false, the rows run out, or ConversationMaxPages pages have been read.  Every page is in a total
// order (newest first, then by ID), which the database cannot promise when many rows share a timestamp, so
// a row is never skipped or repeated at a page boundary:
//
//   - A full page may end in the middle of a run of rows with the same timestamp, so the rows of that last
//     run are held back and read again at the start of the next page.
//   - When a whole page shares one timestamp there is nothing to hold back, and the scan moves on to older
//     rows.  A timestamp shared by more than ConversationPageSize rows loses the ones past the first page.
func scanNewestFirst[T any](fetch func(cursor exp.Expression, limit int) ([]T, error), dateOf func(T) int64, idOf func(T) primitive.ObjectID, visit func([]T) bool) error {

	cursor := exp.Expression(exp.All())

	for range ConversationMaxPages {

		rows, err := fetch(cursor, ConversationPageSize)

		if err != nil {
			return err
		}

		if len(rows) == 0 {
			return nil
		}

		full := len(rows) >= ConversationPageSize

		if full {

			last := dateOf(rows[len(rows)-1])
			held := len(rows)

			for held > 0 && dateOf(rows[held-1]) == last {
				held--
			}

			if held > 0 {
				rows = rows[:held]
				cursor = exp.LessOrEqual("createDate", last)
			} else {
				cursor = exp.LessThan("createDate", last)
			}
		}

		slices.SortStableFunc(rows, func(a T, b T) int {

			if byDate := cmp.Compare(dateOf(b), dateOf(a)); byDate != 0 {
				return byDate
			}

			return strings.Compare(idOf(b).Hex(), idOf(a).Hex())
		})

		if !visit(rows) || !full {
			return nil
		}
	}

	return nil
}

// scanNotifications reads the User's Notifications that match the criteria, newest first, a page at a time
func scanNotifications(session data.Session, userID primitive.ObjectID, query NotificationQuery, criteria exp.Expression, visit func([]model.Notification) bool) error {

	fetch := func(cursor exp.Expression, limit int) ([]model.Notification, error) {
		return query(session, userID, criteria.And(cursor), option.MaxRows(int64(limit)))
	}

	return scanNewestFirst(fetch, func(row model.Notification) int64 { return row.CreateDate }, func(row model.Notification) primitive.ObjectID { return row.NotificationID }, visit)
}

// scanSent reads the User's sent messages of the named types, newest first, a page at a time
func scanSent(session data.Session, userID primitive.ObjectID, query SentQuery, types []string, criteria exp.Expression, visit func([]model.Object) bool) error {

	fetch := func(cursor exp.Expression, limit int) ([]model.Object, error) {
		return query(session, userID, types, criteria.And(cursor), limit)
	}

	return scanNewestFirst(fetch, func(row model.Object) int64 { return row.CreateDate }, func(row model.Object) primitive.ObjectID { return row.ObjectID }, visit)
}

// firstMatching collects the first `limit` rows of a newest-first scan that `keep` accepts, and stops reading
// once it has them
func firstMatching[T any](scan func(visit func([]T) bool) error, keep func(T) bool, limit int) ([]T, error) {

	result := []T{}

	err := scan(func(page []T) bool {

		for _, row := range page {

			if keep(row) {
				result = append(result, row)

				if len(result) >= limit {
					return false
				}
			}
		}

		return true
	})

	return result, err
}

// ScanReceived reads the User's direct messages that match the criteria, newest first, and gathers them into
// at most `limit` conversations by `keyOf`.  It reads as many pages as that takes, so a conversation is not
// left out because newer messages from other people came first.  A conversation is unread if any of its
// messages is, so when the scan stopped early the User's unread messages are read separately, which
// keeps an old unread message from being missed.
func ScanReceived(session data.Session, userID primitive.ObjectID, query NotificationQuery, criteria exp.Expression, limit int, keyOf func(model.Notification) string) ([]ConversationGroup, error) {

	const location = "service.ScanReceived"

	messages := make([]model.Notification, 0, ConversationPageSize)
	groups := []ConversationGroup{}
	stopped := false

	err := scanNotifications(session, userID, query, criteria, func(page []model.Notification) bool {
		messages = append(messages, page...)
		groups = GroupConversationsBy(messages, limit, keyOf)
		stopped = len(groups) >= limit
		return !stopped
	})

	if err != nil {
		return nil, derp.Wrap(err, location, "Reading direct messages")
	}

	if !stopped {
		return groups, nil
	}

	index := make(map[string]int, len(groups))

	for position, group := range groups {
		index[group.key()] = position
	}

	unread := criteria.AndEqual("readDate", int64(math.MaxInt64))

	err = scanNotifications(session, userID, query, unread, func(page []model.Notification) bool {

		for _, message := range page {
			if position, found := index[keyOf(message)]; found {
				groups[position].Unread = true
			}
		}

		return slices.ContainsFunc(groups, func(group ConversationGroup) bool { return !group.Unread })
	})

	if err != nil {
		return nil, derp.Wrap(err, location, "Reading unread direct messages")
	}

	return groups, nil
}

// ScanSent reads the User's sent direct messages, newest first, as far as it takes to settle `groups` and
// fill the room left up to `limit` conversations: every group either has a sent message or is newer than
// all that were read.  `criteria` narrows which of the User's messages are read, and `toMessages` says which
// of what is read are direct messages, and to whom.
func ScanSent(session data.Session, userID primitive.ObjectID, query SentQuery, types []string, criteria exp.Expression, groups []ConversationGroup, limit int, toMessages func([]model.Object) []SentMessage) ([]SentMessage, error) {

	const location = "service.ScanSent"

	objects := make([]model.Object, 0, ConversationPageSize)
	result := []SentMessage{}

	err := scanSent(session, userID, query, types, criteria, func(page []model.Object) bool {
		objects = append(objects, page...)
		result = toMessages(objects)
		return !sentSettled(result, objects[len(objects)-1].CreateDate, groups, limit)
	})

	if err != nil {
		return nil, derp.Wrap(err, location, "Reading sent messages")
	}

	return result, nil
}

// sentSettled returns TRUE when reading older sent messages, back to the date `frontier`, could not change the
// list: each group has its newest sent message or has a newer message than anything left unread, and there
// are enough conversations of sent messages alone to fill the room left in the list
func sentSettled(sent []SentMessage, frontier int64, groups []ConversationGroup, limit int) bool {

	found := make(map[string]struct{}, len(sent))

	for _, message := range sent {
		found[message.key()] = struct{}{}
	}

	for _, group := range groups {

		if _, ok := found[group.key()]; !ok && frontier > group.Latest.CreateDate {
			return false
		}

		delete(found, group.key())
	}

	return len(found) >= limit-len(groups)
}
