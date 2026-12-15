package mastodon

import (
	"github.com/EmissarySocial/emissary/model"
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

// cleaner holds what the cleaning functions need besides the value itself: the server's own address
// (e.g. "https://example.com"), used to put the default avatar and header back on an account whose
// image link had to be dropped.  An empty host leaves such a link blank.
type cleaner struct {
	host string
}

// sanitizeEntity cleans the entities the Mastodon API returns, wherever they are nested.  A value of
// any other type is returned as it was.  host is this server's address, see cleaner.
func sanitizeEntity(value any, host string) any {
	return cleaner{host: host}.clean(value)
}

// clean is the type switch behind sanitizeEntity
func (c cleaner) clean(value any) any {

	switch typed := value.(type) {

	case object.Status:
		return c.sanitizeStatus(typed)

	case *object.Status:
		if typed == nil {
			return typed
		}
		result := c.sanitizeStatus(*typed)
		return &result

	case []object.Status:
		return c.sanitizeStatuses(typed)

	case object.Account:
		return c.sanitizeAccount(typed)

	case *object.Account:
		if typed == nil {
			return typed
		}
		result := c.sanitizeAccount(*typed)
		return &result

	case []object.Account:
		return c.sanitizeAccounts(typed)

	case object.Notification:
		return c.sanitizeNotification(typed)

	case []object.Notification:
		result := make([]object.Notification, len(typed))
		for index := range typed {
			result[index] = c.sanitizeNotification(typed[index])
		}
		return result

	case object.Conversation:
		return c.sanitizeConversation(typed)

	case []object.Conversation:
		result := make([]object.Conversation, len(typed))
		for index := range typed {
			result[index] = c.sanitizeConversation(typed[index])
		}
		return result

	case object.Context:
		typed.Ancestors = c.sanitizeStatuses(typed.Ancestors)
		typed.Descendants = c.sanitizeStatuses(typed.Descendants)
		return typed

	case object.Search:
		typed.Accounts = c.sanitizeAccounts(typed.Accounts)
		typed.Statuses = c.sanitizeStatuses(typed.Statuses)
		typed.Hashtags = c.sanitizeTags(typed.Hashtags)
		return typed

	case []object.Tag:
		return c.sanitizeTags(typed)

	case object.Tag:
		return c.sanitizeTag(typed)

	case object.PreviewCard:
		return c.sanitizeCard(typed)

	case []object.PreviewCard:
		return sanitizeEach(typed, c.sanitizeCard)

	case object.Translation:
		typed.Content = convert.MastodonHTML(typed.Content)
		typed.DetectedSourceLanguage = convert.MastodonText(typed.DetectedSourceLanguage)
		typed.Provider = convert.MastodonText(typed.Provider)
		return typed

	case object.Poll:
		return c.sanitizePoll(typed)

	case *object.Poll:
		if typed == nil {
			return typed
		}
		result := c.sanitizePoll(*typed)
		return &result

	case object.MediaAttachment:
		return c.sanitizeMedia(typed)

	case []object.StatusEdit:
		result := make([]object.StatusEdit, len(typed))
		for index := range typed {
			result[index] = c.sanitizeStatusEdit(typed[index])
		}
		return result

	case object.StatusEdit:
		return c.sanitizeStatusEdit(typed)

	case homeEntry:
		typed.Status = c.sanitizeStatus(typed.Status)
		return typed

	case []homeEntry:
		result := make([]homeEntry, len(typed))
		for index := range typed {
			result[index] = typed[index]
			result[index].Status = c.sanitizeStatus(typed[index].Status)
		}
		return result

	case collectionWithAccountsEntity:
		typed.Accounts = c.sanitizeAccounts(typed.Accounts)
		return typed

	case suggestionEntity:
		typed.Account = c.sanitizeAccount(typed.Account)
		return typed

	case []suggestionEntity:
		result := make([]suggestionEntity, len(typed))
		for index := range typed {
			result[index] = typed[index]
			result[index].Account = c.sanitizeAccount(typed[index].Account)
			if typed[index].Emissary != nil {
				extension := *typed[index].Emissary
				extension.RecommendedBy = c.sanitizeAccounts(extension.RecommendedBy)
				result[index].Emissary = &extension
			}
		}
		return result

	case starterPackEntity:
		return c.sanitizeStarterPack(typed)

	case []starterPackEntity:
		result := make([]starterPackEntity, len(typed))
		for index := range typed {
			result[index] = c.sanitizeStarterPack(typed[index])
		}
		return result
	}

	return value
}

func (c cleaner) sanitizeStarterPack(pack starterPackEntity) starterPackEntity {

	pack.Name = convert.MastodonText(pack.Name)
	pack.Description = convert.MastodonText(pack.Description)
	pack.URL = convert.MastodonURL(pack.URL)
	pack.Accounts = c.sanitizeAccounts(pack.Accounts)

	if pack.Account != nil {
		account := c.sanitizeAccount(*pack.Account)
		pack.Account = &account
	}

	return pack
}

func (c cleaner) sanitizeStatuses(statuses []object.Status) []object.Status {

	if statuses == nil {
		return nil
	}

	result := make([]object.Status, len(statuses))

	for index := range statuses {
		result[index] = c.sanitizeStatus(statuses[index])
	}

	return result
}

// sanitizeStatus cleans a status and everything attached to it: its author, boosted and quoted
// statuses, media, poll, card, mentions, tags and emoji.
func (c cleaner) sanitizeStatus(status object.Status) object.Status {

	status.Content = convert.MastodonHTML(status.Content)
	status.SpoilerText = convert.MastodonText(status.SpoilerText)
	status.Text = convert.MastodonText(status.Text)
	status.URL = convert.MastodonURL(status.URL)
	status.Account = c.sanitizeAccount(status.Account)

	status.MediaAttachments = sanitizeEach(status.MediaAttachments, c.sanitizeMedia)
	status.Emojis = sanitizeEach(status.Emojis, c.sanitizeEmoji)
	status.Tags = sanitizeEach(status.Tags, c.sanitizeStatusTag)
	status.Mentions = sanitizeEach(status.Mentions, c.sanitizeMention)

	if status.Reblog != nil {
		reblog := c.sanitizeStatus(*status.Reblog)
		status.Reblog = &reblog
	}

	if status.Poll != nil {
		poll := c.sanitizePoll(*status.Poll)
		status.Poll = &poll
	}

	if status.Card != nil {
		card := c.sanitizeCard(*status.Card)
		status.Card = &card
	}

	if status.Quote != nil {
		quote := *status.Quote

		if quote.QuotedStatus != nil {
			quoted := c.sanitizeStatus(*quote.QuotedStatus)
			quote.QuotedStatus = &quoted
		}

		status.Quote = &quote
	}

	return status
}

func (c cleaner) sanitizeStatusEdit(edit object.StatusEdit) object.StatusEdit {

	edit.Content = convert.MastodonHTML(edit.Content)
	edit.SpoilerText = convert.MastodonText(edit.SpoilerText)
	edit.Account = c.sanitizeAccount(edit.Account)
	edit.MediaAttachments = sanitizeEach(edit.MediaAttachments, c.sanitizeMedia)
	edit.Emojis = sanitizeEach(edit.Emojis, c.sanitizeEmoji)

	if edit.Poll != nil {
		poll := c.sanitizePoll(*edit.Poll)
		edit.Poll = &poll
	}

	return edit
}

func (c cleaner) sanitizeNotification(notification object.Notification) object.Notification {

	notification.Account = c.sanitizeAccount(notification.Account)

	if notification.Status != nil {
		status := c.sanitizeStatus(*notification.Status)
		notification.Status = &status
	}

	return notification
}

func (c cleaner) sanitizeConversation(conversation object.Conversation) object.Conversation {

	conversation.Accounts = c.sanitizeAccounts(conversation.Accounts)
	conversation.LastStatus = c.sanitizeStatus(conversation.LastStatus)
	return conversation
}

func (c cleaner) sanitizeAccounts(accounts []object.Account) []object.Account {

	if accounts == nil {
		return nil
	}

	result := make([]object.Account, len(accounts))

	for index := range accounts {
		result[index] = c.sanitizeAccount(accounts[index])
	}

	return result
}

// sanitizeAccount cleans a profile: names, bio, profile fields, emoji, and every link
func (c cleaner) sanitizeAccount(account object.Account) object.Account {

	account.Username = convert.MastodonText(account.Username)
	account.Acct = convert.MastodonText(account.Acct)
	account.DisplayName = convert.MastodonText(account.DisplayName)
	account.Note = convert.MastodonHTML(account.Note)
	account.URL = convert.MastodonURL(account.URL)
	account.Avatar = convert.MastodonURL(account.Avatar)
	account.AvatarStatic = convert.MastodonURL(account.AvatarStatic)
	account.Header = convert.MastodonURL(account.Header)
	account.HeaderStatic = convert.MastodonURL(account.HeaderStatic)

	// A blank image fails a whole timeline in Ice Cubes, so a link that was dropped gets the default back
	if c.host != "" {
		account = model.WithMastodonDefaultImages(account, c.host)
	}

	account.Fields = sanitizeEach(account.Fields, func(field object.AccountField) object.AccountField {
		field.Name = convert.MastodonText(field.Name)
		field.Value = convert.MastodonHTML(field.Value)
		return field
	})

	account.Emojis = sanitizeEach(account.Emojis, c.sanitizeEmoji)

	if account.Moved != nil {
		moved := c.sanitizeAccount(*account.Moved)
		account.Moved = &moved
	}

	return account
}

func (c cleaner) sanitizePoll(poll object.Poll) object.Poll {

	poll.Options = sanitizeEach(poll.Options, func(option object.PollOption) object.PollOption {
		option.Title = convert.MastodonText(option.Title)
		return option
	})

	poll.Emojis = sanitizeEach(poll.Emojis, c.sanitizeEmoji)
	return poll
}

func (c cleaner) sanitizeMedia(media object.MediaAttachment) object.MediaAttachment {

	media.Description = convert.MastodonText(media.Description)
	media.URL = convert.MastodonURL(media.URL)
	media.PreviewURL = convert.MastodonURL(media.PreviewURL)
	media.RemoteURL = convert.MastodonURL(media.RemoteURL)
	return media
}

func (c cleaner) sanitizeCard(card object.PreviewCard) object.PreviewCard {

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
			account := c.sanitizeAccount(*author.Account)
			author.Account = &account
		}

		return author
	})

	return card
}

func (c cleaner) sanitizeEmoji(emoji object.CustomEmoji) object.CustomEmoji {

	emoji.ShortCode = convert.MastodonText(emoji.ShortCode)
	emoji.Category = convert.MastodonText(emoji.Category)
	emoji.URL = convert.MastodonURL(emoji.URL)
	emoji.StaticURL = convert.MastodonURL(emoji.StaticURL)
	return emoji
}

func (c cleaner) sanitizeStatusTag(tag object.StatusTag) object.StatusTag {

	tag.Name = convert.MastodonText(tag.Name)
	tag.URL = convert.MastodonURL(tag.URL)
	return tag
}

func (c cleaner) sanitizeMention(mention object.StatusMention) object.StatusMention {

	mention.Username = convert.MastodonText(mention.Username)
	mention.Acct = convert.MastodonText(mention.Acct)
	mention.URL = convert.MastodonURL(mention.URL)
	return mention
}

func (c cleaner) sanitizeTags(tags []object.Tag) []object.Tag {

	if tags == nil {
		return nil
	}

	result := make([]object.Tag, len(tags))

	for index := range tags {
		result[index] = c.sanitizeTag(tags[index])
	}

	return result
}

func (c cleaner) sanitizeTag(tag object.Tag) object.Tag {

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
