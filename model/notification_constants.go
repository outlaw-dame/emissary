package model

import "github.com/benpate/rosetta/sliceof"

// NotificationTypeMention identifies a Notification created because the recipient was tagged (Mention) in an inbound activity
const NotificationTypeMention = "MENTION"

// NotificationTypeReply identifies a Notification created because someone replied to the recipient's content
const NotificationTypeReply = "REPLY"

// NotificationTypeLike identifies a Notification created because someone Liked the recipient's content
const NotificationTypeLike = "LIKE"

// NotificationTypeDislike identifies a Notification created because someone Disliked the recipient's content
const NotificationTypeDislike = "DISLIKE"

// NotificationTypeAnnounce identifies a Notification created because someone Announced (boosted) the recipient's content
const NotificationTypeAnnounce = "ANNOUNCE"

// NotificationTypeFollow identifies a Notification created because someone began following the recipient
const NotificationTypeFollow = "FOLLOW"

// NotificationTypeRecommend identifies a Notification created because a local publication added the
// recipient to its Recommends list.  It has its own channel, RECOMMEND, and no Mastodon API equivalent.
const NotificationTypeRecommend = "RECOMMEND"

// NotificationTypeFeature identifies a Notification created because an account on another server added the
// recipient to a FeaturedCollection (FEP-7aa9), after the recipient's consent was given.  It shares the
// RECOMMEND channel, and is kept out of the Mastodon API (see handler/mastodon/AGENTS.md).
const NotificationTypeFeature = "FEATURE"

// NotificationTypePoll identifies a Notification created because a poll ended: one the recipient wrote,
// or one they voted on.  Mastodon's "poll" notification.
const NotificationTypePoll = "POLL"

// NotificationTypeQuote identifies a Notification created because someone quoted one of the recipient's
// posts, and the recipient's quote policy approved it (FEP-044f, or an FEP-dd4b Announce with commentary).
// It has its own channel, QUOTE, and is Mastodon's "quote" notification.
const NotificationTypeQuote = "QUOTE"

// NotificationTypeDirect identifies a Notification created because someone sent the
// recipient a PRIVATE message, and outranks REPLY and MENTION in the classification ladder
const NotificationTypeDirect = "DIRECT"

// AllNotificationTypes returns every Notification type.  It is the source of the Notification
// schema's enum, so a type cannot be produced and then refused at save.
func AllNotificationTypes() []string {
	return []string{
		NotificationTypeDirect,
		NotificationTypeMention,
		NotificationTypeReply,
		NotificationTypeLike,
		NotificationTypeDislike,
		NotificationTypeAnnounce,
		NotificationTypeFollow,
		NotificationTypeRecommend,
		NotificationTypeFeature,
		NotificationTypePoll,
		NotificationTypeQuote,
	}
}

// Subtype is a per-Type discriminant.  Its VOCABULARY DEPENDS ON Type: DIRECT carries the message's
// codec (MLS / PLAINTEXT); every other type carries the recipient's follow-state for the actor at
// receipt time (FOLLOWING / NOT_FOLLOWING).  Read Subtype only after switching on Type.

// NotificationSubtypeFollowing marks a Notification whose actor was followed by the recipient at receipt time
const NotificationSubtypeFollowing = "FOLLOWING"

// NotificationSubtypeNotFollowing marks a Notification whose actor was NOT followed by the recipient at receipt time
const NotificationSubtypeNotFollowing = "NOT_FOLLOWING"

// NotificationSubtypeMLS marks a DIRECT Notification whose message is MLS ciphertext
// ("message/mls"), which the server can point at but never render
const NotificationSubtypeMLS = "MLS"

// NotificationSubtypePlaintext marks a DIRECT Notification whose message is readable (non-MLS)
// content.  Private, but not encrypted end-to-end.
const NotificationSubtypePlaintext = "PLAINTEXT"

// NotificationChannelDirectMessage enables notifications for private messages, and is
// NOT split by follow-state the way the mention channels are
const NotificationChannelDirectMessage = "DIRECT_MESSAGE"

// NotificationChannelMentionFollowing enables notifications for mentions by people the recipient follows
const NotificationChannelMentionFollowing = "MENTION_FOLLOWING"

// NotificationChannelMentionNotFollowing enables notifications for mentions by people the recipient does not follow
const NotificationChannelMentionNotFollowing = "MENTION_NOT_FOLLOWING"

// NotificationChannelReply enables notifications for replies to the recipient's posts
const NotificationChannelReply = "REPLY"

// NotificationChannelFollow enables notifications for new followers
const NotificationChannelFollow = "FOLLOW"

// NotificationChannelReaction enables notifications for likes, dislikes, and boosts
const NotificationChannelReaction = "REACTION"

// NotificationChannelRecommend enables notifications for a publication adding the recipient to its
// Recommends list, and for someone adding the recipient to a Collection (FEP-7aa9).  It is on by default, unlike FOLLOW: a recommendation is rare, and it asks the
// recipient to decide something (recommend back, or remove themselves).
const NotificationChannelRecommend = "RECOMMEND"

// NotificationChannelPoll enables notifications for poll results: a poll the recipient wrote, or one
// they voted on, has ended.  It is on by default, as Mastodon's poll notification is: the recipient
// asked for this result by posting or voting.
const NotificationChannelPoll = "POLL"

// NotificationChannelQuote enables notifications for quotes of the recipient's posts.  It is on by
// default, as Mastodon's quote notification is: a quote is commentary on what the recipient wrote, and
// the recipient may want to revoke it.
const NotificationChannelQuote = "QUOTE"

// AllNotificationChannels returns every notification channel a User may enable,
// in display order
func AllNotificationChannels() sliceof.String {

	// This is the source of the User schema's enum, so a channel missing here cannot be
	// saved through a form even though the constant exists.
	return sliceof.String{
		NotificationChannelDirectMessage,
		NotificationChannelMentionFollowing,
		NotificationChannelMentionNotFollowing,
		NotificationChannelReply,
		NotificationChannelFollow,
		NotificationChannelReaction,
		NotificationChannelRecommend,
		NotificationChannelPoll,
		NotificationChannelQuote,
	}
}

// DefaultNotificationChannels returns the channels enabled for new Users
func DefaultNotificationChannels() sliceof.String {

	// Conversational events (direct messages, mentions, replies), recommendations, and poll results notify by
	// default; ambient events (followers, reactions) are opt-in. An EMPTY slice is a valid,
	// deliberate state meaning "everything off".
	return sliceof.String{
		NotificationChannelDirectMessage,
		NotificationChannelMentionFollowing,
		NotificationChannelMentionNotFollowing,
		NotificationChannelReply,
		NotificationChannelRecommend,
		NotificationChannelPoll,
		NotificationChannelQuote,
	}
}
