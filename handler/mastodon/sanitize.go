package mastodon

import (
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/benpate/toot/object"
)

// Everything the API returns about a post or a person can have come from another server, and
// another server can send anything.  Mastodon cleans that text when it receives it.  Emissary
// keeps remote posts as they arrived, so it cleans them on the way out instead, here, once,
// for every route (see JSONSerializer and marshalJSON).
//
// Markup fields (content, bio, profile field values, card html) go through convert.MastodonHTML.
// Plain text fields (names, content warnings, alt text, poll options) go through
// convert.MastodonText, and links through convert.MastodonURL.  Every function here returns a
// copy and leaves its argument alone, because the same value can sit in a cache or be shared
// by several responses.

// sanitizeEntity cleans the entities the Mastodon API returns, wherever they are nested.  A value of
// any other type is returned as it was.
func sanitizeEntity(value any) any {

	switch typed := value.(type) {

	case object.Status:
		return sanitizeStatus(typed)

	case *object.Status:
		if typed == nil {
			return typed
		}
		result := sanitizeStatus(*typed)
		return &result

	case []object.Status:
		return sanitizeStatuses(typed)

	case object.Account:
		return sanitizeAccount(typed)

	case *object.Account:
		if typed == nil {
			return typed
		}
		result := sanitizeAccount(*typed)
		return &result

	case []object.Account:
		return sanitizeAccounts(typed)

	case object.Notification:
		return sanitizeNotification(typed)

	case []object.Notification:
		result := make([]object.Notification, len(typed))
		for index := range typed {
			result[index] = sanitizeNotification(typed[index])
		}
		return result

	case object.Conversation:
		return sanitizeConversation(typed)

	case []object.Conversation:
		result := make([]object.Conversation, len(typed))
		for index := range typed {
			result[index] = sanitizeConversation(typed[index])
		}
		return result

	case object.Context:
		typed.Ancestors = sanitizeStatuses(typed.Ancestors)
		typed.Descendants = sanitizeStatuses(typed.Descendants)
		return typed

	case object.Search:
		typed.Accounts = sanitizeAccounts(typed.Accounts)
		typed.Statuses = sanitizeStatuses(typed.Statuses)
		typed.Hashtags = sanitizeTags(typed.Hashtags)
		return typed

	case []object.Tag:
		return sanitizeTags(typed)

	case object.Tag:
		return sanitizeTag(typed)

	case object.Poll:
		return sanitizePoll(typed)

	case *object.Poll:
		if typed == nil {
			return typed
		}
		result := sanitizePoll(*typed)
		return &result

	case object.MediaAttachment:
		return sanitizeMedia(typed)

	case []object.StatusEdit:
		result := make([]object.StatusEdit, len(typed))
		for index := range typed {
			result[index] = sanitizeStatusEdit(typed[index])
		}
		return result

	case object.StatusEdit:
		return sanitizeStatusEdit(typed)

	case homeEntry:
		typed.Status = sanitizeStatus(typed.Status)
		return typed

	case []homeEntry:
		result := make([]homeEntry, len(typed))
		for index := range typed {
			result[index] = typed[index]
			result[index].Status = sanitizeStatus(typed[index].Status)
		}
		return result

	case collectionWithAccountsEntity:
		typed.Accounts = sanitizeAccounts(typed.Accounts)
		return typed

	case suggestionEntity:
		typed.Account = sanitizeAccount(typed.Account)
		return typed

	case []suggestionEntity:
		result := make([]suggestionEntity, len(typed))
		for index := range typed {
			result[index] = typed[index]
			result[index].Account = sanitizeAccount(typed[index].Account)
			if typed[index].Emissary != nil {
				extension := *typed[index].Emissary
				extension.RecommendedBy = sanitizeAccounts(extension.RecommendedBy)
				result[index].Emissary = &extension
			}
		}
		return result

	case starterPackEntity:
		return sanitizeStarterPack(typed)

	case []starterPackEntity:
		result := make([]starterPackEntity, len(typed))
		for index := range typed {
			result[index] = sanitizeStarterPack(typed[index])
		}
		return result
	}

	return value
}

func sanitizeStarterPack(pack starterPackEntity) starterPackEntity {

	pack.Name = convert.MastodonText(pack.Name)
	pack.Description = convert.MastodonText(pack.Description)
	pack.URL = convert.MastodonURL(pack.URL)
	pack.Accounts = sanitizeAccounts(pack.Accounts)

	if pack.Account != nil {
		account := sanitizeAccount(*pack.Account)
		pack.Account = &account
	}

	return pack
}

func sanitizeStatuses(statuses []object.Status) []object.Status {

	if statuses == nil {
		return nil
	}

	result := make([]object.Status, len(statuses))

	for index := range statuses {
		result[index] = sanitizeStatus(statuses[index])
	}

	return result
}

// sanitizeStatus cleans a status and everything attached to it: its author, boosted and quoted
// statuses, media, poll, card, mentions, tags and emoji.
func sanitizeStatus(status object.Status) object.Status {

	status.Content = convert.MastodonHTML(status.Content)
	status.SpoilerText = convert.MastodonText(status.SpoilerText)
	status.Text = convert.MastodonText(status.Text)
	status.URL = convert.MastodonURL(status.URL)
	status.Account = sanitizeAccount(status.Account)

	status.MediaAttachments = sanitizeEach(status.MediaAttachments, sanitizeMedia)
	status.Emojis = sanitizeEach(status.Emojis, sanitizeEmoji)
	status.Tags = sanitizeEach(status.Tags, sanitizeStatusTag)
	status.Mentions = sanitizeEach(status.Mentions, sanitizeMention)

	if status.Reblog != nil {
		reblog := sanitizeStatus(*status.Reblog)
		status.Reblog = &reblog
	}

	if status.Poll != nil {
		poll := sanitizePoll(*status.Poll)
		status.Poll = &poll
	}

	if status.Card != nil {
		card := sanitizeCard(*status.Card)
		status.Card = &card
	}

	if status.Quote != nil {
		quote := *status.Quote

		if quote.QuotedStatus != nil {
			quoted := sanitizeStatus(*quote.QuotedStatus)
			quote.QuotedStatus = &quoted
		}

		status.Quote = &quote
	}

	return status
}

func sanitizeStatusEdit(edit object.StatusEdit) object.StatusEdit {

	edit.Content = convert.MastodonHTML(edit.Content)
	edit.SpoilerText = convert.MastodonText(edit.SpoilerText)
	edit.Account = sanitizeAccount(edit.Account)
	edit.MediaAttachments = sanitizeEach(edit.MediaAttachments, sanitizeMedia)
	edit.Emojis = sanitizeEach(edit.Emojis, sanitizeEmoji)

	if edit.Poll != nil {
		poll := sanitizePoll(*edit.Poll)
		edit.Poll = &poll
	}

	return edit
}

func sanitizeNotification(notification object.Notification) object.Notification {

	notification.Account = sanitizeAccount(notification.Account)

	if notification.Status != nil {
		status := sanitizeStatus(*notification.Status)
		notification.Status = &status
	}

	return notification
}

func sanitizeConversation(conversation object.Conversation) object.Conversation {

	conversation.Accounts = sanitizeAccounts(conversation.Accounts)
	conversation.LastStatus = sanitizeStatus(conversation.LastStatus)
	return conversation
}

func sanitizeAccounts(accounts []object.Account) []object.Account {

	if accounts == nil {
		return nil
	}

	result := make([]object.Account, len(accounts))

	for index := range accounts {
		result[index] = sanitizeAccount(accounts[index])
	}

	return result
}

// sanitizeAccount cleans a profile: names, bio, profile fields, emoji, and every link
func sanitizeAccount(account object.Account) object.Account {

	account.Username = convert.MastodonText(account.Username)
	account.Acct = convert.MastodonText(account.Acct)
	account.DisplayName = convert.MastodonText(account.DisplayName)
	account.Note = convert.MastodonHTML(account.Note)
	account.URL = convert.MastodonURL(account.URL)
	account.Avatar = convert.MastodonURL(account.Avatar)
	account.AvatarStatic = convert.MastodonURL(account.AvatarStatic)
	account.Header = convert.MastodonURL(account.Header)
	account.HeaderStatic = convert.MastodonURL(account.HeaderStatic)

	account.Fields = sanitizeEach(account.Fields, func(field object.AccountField) object.AccountField {
		field.Name = convert.MastodonText(field.Name)
		field.Value = convert.MastodonHTML(field.Value)
		return field
	})

	account.Emojis = sanitizeEach(account.Emojis, sanitizeEmoji)

	if account.Moved != nil {
		moved := sanitizeAccount(*account.Moved)
		account.Moved = &moved
	}

	return account
}

func sanitizePoll(poll object.Poll) object.Poll {

	poll.Options = sanitizeEach(poll.Options, func(option object.PollOption) object.PollOption {
		option.Title = convert.MastodonText(option.Title)
		return option
	})

	poll.Emojis = sanitizeEach(poll.Emojis, sanitizeEmoji)
	return poll
}

func sanitizeMedia(media object.MediaAttachment) object.MediaAttachment {

	media.Description = convert.MastodonText(media.Description)
	media.URL = convert.MastodonURL(media.URL)
	media.PreviewURL = convert.MastodonURL(media.PreviewURL)
	media.RemoteURL = convert.MastodonURL(media.RemoteURL)
	return media
}

func sanitizeCard(card object.PreviewCard) object.PreviewCard {

	card.Title = convert.MastodonText(card.Title)
	card.Description = convert.MastodonText(card.Description)
	card.AuthorName = convert.MastodonText(card.AuthorName)
	card.ProviderName = convert.MastodonText(card.ProviderName)
	card.ImageDescription = convert.MastodonText(card.ImageDescription)
	card.HTML = convert.MastodonHTML(card.HTML)
	card.URL = convert.MastodonURL(card.URL)
	card.AuthorURL = convert.MastodonURL(card.AuthorURL)
	card.ProviderURL = convert.MastodonURL(card.ProviderURL)
	card.Image = convert.MastodonURL(card.Image)
	card.EmbedURL = convert.MastodonURL(card.EmbedURL)

	card.Authors = sanitizeEach(card.Authors, func(author object.PreviewCardAuthor) object.PreviewCardAuthor {
		author.Name = convert.MastodonText(author.Name)
		author.URL = convert.MastodonURL(author.URL)

		if author.Account != nil {
			account := sanitizeAccount(*author.Account)
			author.Account = &account
		}

		return author
	})

	return card
}

func sanitizeEmoji(emoji object.CustomEmoji) object.CustomEmoji {

	emoji.ShortCode = convert.MastodonText(emoji.ShortCode)
	emoji.Category = convert.MastodonText(emoji.Category)
	emoji.URL = convert.MastodonURL(emoji.URL)
	emoji.StaticURL = convert.MastodonURL(emoji.StaticURL)
	return emoji
}

func sanitizeStatusTag(tag object.StatusTag) object.StatusTag {

	tag.Name = convert.MastodonText(tag.Name)
	tag.URL = convert.MastodonURL(tag.URL)
	return tag
}

func sanitizeMention(mention object.StatusMention) object.StatusMention {

	mention.Username = convert.MastodonText(mention.Username)
	mention.Acct = convert.MastodonText(mention.Acct)
	mention.URL = convert.MastodonURL(mention.URL)
	return mention
}

func sanitizeTags(tags []object.Tag) []object.Tag {

	if tags == nil {
		return nil
	}

	result := make([]object.Tag, len(tags))

	for index := range tags {
		result[index] = sanitizeTag(tags[index])
	}

	return result
}

func sanitizeTag(tag object.Tag) object.Tag {

	tag.Name = convert.MastodonText(tag.Name)
	tag.URL = convert.MastodonURL(tag.URL)
	return tag
}

// sanitizeEach returns a cleaned copy of a slice, so the original's backing array is never written.
// A nil slice stays nil.
func sanitizeEach[T any, S ~[]T](items S, clean func(T) T) S {

	if items == nil {
		return nil
	}

	result := make(S, len(items))

	for index := range items {
		result[index] = clean(items[index])
	}

	return result
}
