package mastodon

import (
	"html"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const (
	conversationWorkers = 8 // Conversations built at the same time
)

// The grouping of direct messages into conversations is shared with the web conversation view
// (service/conversation.go), so a conversation means the same thing on both.
type (
	conversationGroup = service.ConversationGroup
	sentMessage       = service.SentMessage
)

// senderKey groups a received message under the person who sent it, which is how the Mastodon API
// lists a conversation
func senderKey(message model.Notification) string {
	return message.Actor.ProfileURL
}

var (
	encodeConversationID = service.EncodeConversationID
	decodeConversationID = service.DecodeConversationID
	addSentMessages      = service.AddSentMessages
	sentTo               = service.SentTo
)

// sentDirectMessages returns the direct messages a User has sent, newest first, once per recipient, reading
// back as far as it takes to settle the conversations in `groups` and fill the list up to `limit`.
// `criteria` narrows which of the User's messages are read.
func sentDirectMessages(factory *service.Factory, session data.Session, userID primitive.ObjectID, criteria exp.Expression, groups []conversationGroup, limit int) ([]sentMessage, error) {

	sent, err := service.ScanSent(session, userID, factory.Object().QuerySentDirect, []string{vocab.ObjectTypeNote}, criteria, groups, limit, service.SentMessagesByRecipient)

	if err != nil {
		return nil, derp.Wrap(err, "handler.mastodon.sentDirectMessages", "Querying sent messages")
	}

	return sent, nil
}

// directMessageStatus builds a Status from what a direct-message notification saved, for when the
// message itself cannot be fetched from the sender's server.
func directMessageStatus(notification model.Notification, account object.Account) object.Status {

	return object.Status{
		ID:         model.EncodeRemoteStatusID(notification.ObjectURL),
		URI:        notification.ObjectURL,
		URL:        notification.ObjectURL,
		CreatedAt:  model.MastodonDate(time.UnixMilli(notification.CreateDate)),
		Visibility: "direct",
		Account:    account,
		Content:    "<p>" + html.EscapeString(notification.ObjectSummary) + "</p>",
		Text:       notification.ObjectSummary,
	}
}

// conversationToToot builds the Conversation for one person's messages: the sender as the participant,
// and their latest message as the last status.
func conversationToToot(factory *service.Factory, session data.Session, auth model.Authorization, group conversationGroup, self object.Account, accounts *accountMemo) object.Conversation {

	client := factory.ActivityStream().UserClient(auth.UserID)

	account, _ := accounts.get(group.ActorURL, func() (object.Account, bool) {

		if loaded, found := loadAccount(client, factory, session, group.ActorURL); found {
			return loaded, true
		}

		// A person the User has only sent messages to has no saved notification to describe them
		if group.Latest.Actor.ProfileURL == "" {
			return model.RemoteActorAccount(group.ActorURL, "", "", time.Time{}, factory.Host()), true
		}

		return group.Latest.Actor.Toot(factory.Host()), true
	})

	var status object.Status

	if group.Sent != nil && group.Sent.Date >= group.LatestDate() {

		// The User's own message is saved here, so it never needs fetching
		status = documentToStatus(streams.NewDocument(group.Sent.Note), self)

	} else {

		loaded, err := statusForPostURL(factory, session, auth, group.Latest.ObjectURL, "handler.mastodon_conversationToToot")

		if err != nil {
			loaded = directMessageStatus(group.Latest, account)
		}

		status = loaded
	}

	status.Visibility = "direct"

	return object.Conversation{
		ID:         encodeConversationID(group.ActorURL),
		Unread:     group.Unread,
		Accounts:   []object.Account{account},
		LastStatus: status,
	}
}

// https://docs.joinmastodon.org/methods/conversations/

// GetConversations implements the Mastodon "get conversations" endpoint: one conversation per person the User has
// exchanged direct messages with, newest first, as one page. Encrypted messages cannot be shown and are left out.
func GetConversations(serverFactory *server.Factory) func(model.Authorization, txn.GetConversations) ([]object.Conversation, toot.PageInfo, error) {

	const location = "handler.mastodon.GetConversations"

	return func(auth model.Authorization, t txn.GetConversations) ([]object.Conversation, toot.PageInfo, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return []object.Conversation{}, toot.PageInfo{}, err
		}

		defer cancel()

		// Read the User's latest direct messages into one conversation per sender, then add the messages the User sent
		limit := int(pageLimit(t.Limit))
		criteria := exp.Equal("type", model.NotificationTypeDirect).AndNotEqual("subtype", model.NotificationSubtypeMLS)
		groups, err := service.ScanReceived(session, auth.UserID, factory.Notification().QueryByUserID, criteria, limit, senderKey)

		if err != nil {
			return []object.Conversation{}, toot.PageInfo{}, derp.Wrap(err, location, "Querying direct messages")
		}

		sent, err := sentDirectMessages(factory, session, auth.UserID, exp.All(), groups, limit)

		if err != nil {
			return []object.Conversation{}, toot.PageInfo{}, derp.Wrap(err, location, "Reading sent messages")
		}

		groups = addSentMessages(groups, sent, limit)

		user := model.NewUser()

		if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
			return []object.Conversation{}, toot.PageInfo{}, derp.Wrap(err, location, "Loading user")
		}

		self := user.Toot(factory.Host())
		result := make([]object.Conversation, len(groups))
		accounts := newAccountMemo()

		// Build the conversations in parallel, keeping their order

		var waitGroup sync.WaitGroup
		slots := make(chan struct{}, conversationWorkers)

		for index := range groups {

			waitGroup.Add(1)
			slots <- struct{}{}

			go func(index int) {
				defer recoverGoroutine(location)
				defer waitGroup.Done()
				defer func() { <-slots }()
				result[index] = conversationToToot(factory, session, auth, groups[index], self, accounts)
			}(index)
		}

		waitGroup.Wait()

		return result, toot.PageInfo{}, nil
	}
}

// conversationMessages returns the User's direct messages from the person a conversation ID names.
func conversationMessages(factory *service.Factory, session data.Session, auth model.Authorization, conversationID string) ([]model.Notification, error) {

	actorURL, ok := decodeConversationID(conversationID)

	if !ok {
		return nil, derp.NotFound("handler.mastodon.conversationMessages", "Unrecognized conversation", conversationID)
	}

	criteria := exp.Equal("type", model.NotificationTypeDirect).AndEqual("actor.profileUrl", actorURL)
	return factory.Notification().QueryByUserID(session, auth.UserID, criteria)
}

// DeleteConversation implements the Mastodon "remove conversation" endpoint, which removes the User's
// direct messages from that person. One that is already gone counts as done.
func DeleteConversation(serverFactory *server.Factory) func(model.Authorization, txn.DeleteConversation) (struct{}, error) {

	const location = "handler.mastodon.DeleteConversation"

	return func(auth model.Authorization, t txn.DeleteConversation) (struct{}, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return struct{}{}, err
		}

		defer cancel()

		messages, err := conversationMessages(factory, session, auth, t.ID)

		if err != nil {
			return struct{}{}, derp.Wrap(err, location, "Finding conversation", t.ID, derp.WithBadRequest())
		}

		for index := range messages {
			if err := factory.Notification().Delete(session, &messages[index], "Removed via Mastodon API"); err != nil {
				return struct{}{}, derp.Wrap(err, location, "Removing message", t.ID)
			}
		}

		return struct{}{}, nil
	}
}

// PostConversationRead implements the Mastodon "mark conversation read" endpoint.
func PostConversationRead(serverFactory *server.Factory) func(model.Authorization, txn.PostConversationRead) (struct{}, error) {

	const location = "handler.mastodon.PostConversationRead"

	return func(auth model.Authorization, t txn.PostConversationRead) (struct{}, error) {

		factory, session, cancel, err := statusSession(serverFactory, t.Host, location)

		if err != nil {
			return struct{}{}, err
		}

		defer cancel()

		messages, err := conversationMessages(factory, session, auth, t.ID)

		if err != nil {
			return struct{}{}, derp.Wrap(err, location, "Finding conversation", t.ID, derp.WithBadRequest())
		}

		// One update for the thread, limited to this User's own unread rows (which also tells their open conversation views)
		unread := make([]primitive.ObjectID, 0, len(messages))

		for index := range messages {
			if !messages[index].IsRead() {
				unread = append(unread, messages[index].NotificationID)
			}
		}

		if err := factory.Notification().MarkRead(session, auth.UserID, unread, time.Now().Unix()); err != nil {
			return struct{}{}, derp.Wrap(err, location, "Marking messages read", t.ID)
		}

		return struct{}{}, nil
	}
}

// conversationForActor builds the User's conversation with one person, as GetConversations lists it
func conversationForActor(factory *service.Factory, session data.Session, auth model.Authorization, actorURL string) (object.Conversation, error) {

	const location = "handler.mastodon.conversationForActor"

	// That person's direct messages to the User (encrypted ones cannot be shown)
	criteria := exp.Equal("type", model.NotificationTypeDirect).
		AndNotEqual("subtype", model.NotificationSubtypeMLS).
		AndEqual("actor.profileUrl", actorURL)

	received, err := service.ScanReceived(session, auth.UserID, factory.Notification().QueryByUserID, criteria, 1, senderKey)

	if err != nil {
		return object.Conversation{}, derp.Wrap(err, location, "Querying direct messages", actorURL)
	}

	sent, err := sentDirectMessages(factory, session, auth.UserID, exp.Equal("permissions", actorURL), received, 1)

	if err != nil {
		return object.Conversation{}, derp.Wrap(err, location, "Reading sent messages")
	}

	groups := addSentMessages(received, sentTo(sent, actorURL), 1)

	if len(groups) == 0 {
		return object.Conversation{}, derp.NotFound(location, "No direct messages with this person", actorURL)
	}

	user := model.NewUser()

	if err := factory.User().LoadByID(session, auth.UserID, &user); err != nil {
		return object.Conversation{}, derp.Wrap(err, location, "Loading user")
	}

	return conversationToToot(factory, session, auth, groups[0], user.Toot(factory.Host()), newAccountMemo()), nil
}
