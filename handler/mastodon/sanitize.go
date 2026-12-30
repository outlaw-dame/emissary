package mastodon

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/convert"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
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
//
// A cleaner lives for one response.  It remembers the notes it has cleaned, because a page of posts by
// one author carries that author's note in every post.
type cleaner struct {
	host  string
	notes map[string]string
	media MediaRewriter // when set, pictures on other servers are served through this server (see MediaRewriter)
}

// sanitizeEntity cleans everything that the Mastodon API writes, wherever it is nested.  The entities
// from toot are cleaned field by field below.  Any other value (Emissary's own entities, maps, slices
// of either) is walked by reflection, so a new entity type is cleaned without being listed anywhere
// (see walk).  host is this server's address, see cleaner.
func sanitizeEntity(value any, host string) any {
	return sanitizeEntityWith(value, host, nil)
}

// sanitizeEntityWith is sanitizeEntity for a response whose remote pictures are rewritten by media
func sanitizeEntityWith(value any, host string, media MediaRewriter) any {
	return cleaner{host: host, notes: map[string]string{}, media: media}.clean(value)
}

// clean is the type switch behind sanitizeEntity.  It lists the toot entities whose fields need
// different cleaning (markup, plain text, links), and sends everything else to walk.
func (c cleaner) clean(value any) any {

	switch typed := value.(type) {

	case object.Status:
		return c.sanitizeStatus(typed)

	case object.Account:
		return c.sanitizeAccount(typed)

	case object.Notification:
		return c.sanitizeNotification(typed)

	case object.Conversation:
		return c.sanitizeConversation(typed)

	case object.Context:
		typed.Ancestors = c.sanitizeStatuses(typed.Ancestors)
		typed.Descendants = c.sanitizeStatuses(typed.Descendants)
		return typed

	case object.Search:
		typed.Accounts = c.sanitizeAccounts(typed.Accounts)
		typed.Statuses = c.sanitizeStatuses(typed.Statuses)
		typed.Hashtags = c.sanitizeTags(typed.Hashtags)
		return typed

	case object.Tag:
		return c.sanitizeTag(typed)

	case object.PreviewCard:
		return c.sanitizeCard(typed)

	case object.Translation:
		typed.Content = convert.MastodonStatusHTML(typed.Content)
		typed.DetectedSourceLanguage = convert.MastodonText(typed.DetectedSourceLanguage)
		typed.Provider = convert.MastodonText(typed.Provider)
		return typed

	case object.Poll:
		return c.sanitizePoll(typed)

	case object.MediaAttachment:
		return c.sanitizeMedia(typed)

	case object.StatusEdit:
		return c.sanitizeStatusEdit(typed)

	case object.CustomEmoji:
		return c.sanitizeEmoji(typed)
	}

	return c.walk(value)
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

	status.Content = convert.MastodonStatusHTML(status.Content)
	status.SpoilerText = convert.MastodonText(status.SpoilerText)
	status.Text = convert.MastodonText(status.Text)
	status.URL = convert.MastodonURL(status.URL)
	status.URI = convert.MastodonURL(status.URI)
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

// bio cleans an account's note, once for each distinct note in a response
func (c cleaner) bio(note string) string {

	if note == "" {
		return ""
	}

	if cleaned, ok := c.notes[note]; ok {
		return cleaned
	}

	cleaned := convert.MastodonHTMLLimit(note, convert.MastodonMaxBio)

	// The notes of one response are bounded by its size, but a map that is not bounded is a trap for the next caller
	if c.notes != nil && len(c.notes) < 256 {
		c.notes[note] = cleaned
	}

	return cleaned
}

// proxied returns the address of this server's copy of a picture on another server, or the address unchanged when
// there is no proxy.  Run it on an address that has already been cleaned.
func (c cleaner) proxied(address string, purpose mediaproxy.Purpose) string {

	if c.media == nil {
		return address
	}

	return c.media(address, purpose)
}

// sanitizeAccount cleans a profile: names, bio, profile fields, emoji, and every link
func (c cleaner) sanitizeAccount(account object.Account) object.Account {

	account.Username = convert.MastodonText(account.Username)
	account.Acct = convert.MastodonText(account.Acct)
	account.DisplayName = convert.MastodonText(account.DisplayName)
	account.Note = c.bio(account.Note)
	account.URL = convert.MastodonURL(account.URL)
	account.Avatar = c.proxied(convert.MastodonURL(account.Avatar), mediaproxy.Avatar)
	account.AvatarStatic = c.proxied(convert.MastodonURL(account.AvatarStatic), mediaproxy.Avatar)
	account.Header = c.proxied(convert.MastodonURL(account.Header), mediaproxy.Header)
	account.HeaderStatic = c.proxied(convert.MastodonURL(account.HeaderStatic), mediaproxy.Header)

	// A blank image fails a whole timeline in Ice Cubes, so a link that was dropped gets the default back
	if c.host != "" {
		account = model.WithMastodonDefaultImages(account, c.host)
	}

	account.Fields = sanitizeEach(account.Fields, func(field object.AccountField) object.AccountField {
		field.Name = convert.MastodonText(field.Name)
		field.Value = convert.MastodonHTMLLimit(field.Value, convert.MastodonMaxField)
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

	media.ID = cleanMediaID(media.ID)
	media.Description = convert.MastodonText(media.Description)
	media.URL = convert.MastodonURL(media.URL)
	media.PreviewURL = c.proxied(convert.MastodonURL(media.PreviewURL), mediaproxy.Preview)
	media.RemoteURL = convert.MastodonURL(media.RemoteURL)

	// RULE: only a picture is served through the proxy.  Video, gifv and audio cannot be redrawn in this
	// process, and relaying them from a route with no login would make this server a bandwidth relay for
	// anyone with an address (it would also have to answer Range requests for players to seek).  So they
	// stay direct, and only their preview (a still) is proxied above.
	if media.Type == "image" {
		media.URL = c.proxied(media.URL, mediaproxy.Media)
		media.RemoteURL = c.proxied(media.RemoteURL, mediaproxy.Media)
	}

	media.Blurhash = convert.MastodonBlurhash(media.Blurhash)
	return media
}

// cleanMediaID keeps a media id that is plain text.  A document without an id of its own is given its address
// as the id (see mediaAttachments), so a "javascript:" address that was blanked as a URL would otherwise still
// come out as the id.  An id that looks like an address but is not a web address becomes a short hash of itself,
// which is stable and says nothing about where the file is.
func cleanMediaID(id string) string {

	id = convert.MastodonText(id)

	if !strings.Contains(id, ":") || convert.MastodonURL(id) != "" {
		return id
	}

	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:8])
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
	// The preview picture is fetched by the viewer's browser, so it goes through the proxy like any
	// other remote picture.  EmbedURL is a page or an iframe address, not a picture, so it stays as it is.
	card.Image = c.proxied(convert.MastodonURL(card.Image), mediaproxy.Preview)
	card.EmbedURL = convert.MastodonURL(card.EmbedURL)
	card.Blurhash = convert.MastodonBlurhash(card.Blurhash)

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
	// RULE: emoji addresses stay direct.  Custom emoji are often animated (APNG, WebP) and the proxy
	// would flatten them to one frame.  Proxying only static_url would not help either, because url
	// carries the same remote host and still gives away the viewer's address.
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
