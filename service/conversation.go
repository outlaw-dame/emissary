package service

import (
	"cmp"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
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

	// ConversationScan is the most direct messages read to build a list
	ConversationScan = 200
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

// GroupConversations gathers direct messages (newest first) into one conversation per sender, ordered by
// each conversation's latest message and stopping at limit. A conversation is unread if any of its messages is.
func GroupConversations(messages []model.Notification, limit int) []ConversationGroup {

	return GroupConversationsBy(messages, limit, func(message model.Notification) string {
		return message.Actor.ProfileURL
	})
}

// GroupConversationsBy is GroupConversations with the conversation chosen by `keyOf`.  A message whose
// key is empty belongs to none and is skipped.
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

// QuerySentDirect returns the User's newest messages of the named types (a Note, and a Question for a
// poll), newest first.  The query is always scoped to the User, so no one else's message is read.
func (service *Object) QuerySentDirect(session data.Session, userID primitive.ObjectID, types ...string) ([]model.Object, error) {

	const location = "service.Object.QuerySentDirect"

	if userID.IsZero() {
		return nil, derp.BadRequest(location, "A User is required")
	}

	criteria := exp.Equal("userId", userID).And(exp.In("value.type", types))
	objects, err := service.Range(session, criteria, option.SortDesc("createDate"), option.MaxRows(ConversationScan))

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
