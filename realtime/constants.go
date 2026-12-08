package realtime

// TopicAll represents all SSE topics
const TopicAll = 0

// TopicUpdated is triggered when a Stream or User is updated
const TopicUpdated = 1

// TopicChildUpdated is triggered when the child of a Stream is updated
const TopicChildUpdated = 2

// TopicNewReplies is triggered when there are one or more new replies to an Inbox message
const TopicNewReplies = 3

// TopicImportProgress is triggered to report progress during an import operation
const TopicImportProgress = 4

// TopicFollowingUpdated is triggered when a Following record has a new status
const TopicFollowingUpdated = 8

// TopicInboxActivity is triggered when there is new activity in a User's Inbox
const TopicInboxActivity = 5

// TopicInboxActivity_DirectMessage is triggered when a new Direct Message is received
const TopicInboxActivity_DirectMessage = 6

// TopicInboxActivity_DirectMessage_MLS is triggered when a new Direct Message with mediaType "message/mls" is received
const TopicInboxActivity_DirectMessage_MLS = 7

// TopicNotification is triggered when a User receives a new Notification (mention, reply, like, follow, etc.)
const TopicNotification = 9

// TopicStreamSourceUpdated is triggered when the StreamSource attached to a Stream is updated.
// It is addressed by the STREAM's ID, not the StreamSource's: the settings screen that watches it
// is a Stream page, and a Stream has at most one source.
const TopicStreamSourceUpdated = 10

// TopicNewsItem is triggered when a new NewsItem lands in a User's home timeline.
// It is addressed by the USER's ID, and carries the NewsItem's ID in Message.RecordID.
const TopicNewsItem = 11

// TopicDirectMessageSent is triggered when a User sends a direct message.
// It is addressed by the USER's ID, and carries the sent Object's ID in Message.RecordID.
const TopicDirectMessageSent = 12

// TopicNotificationLog wakes the durable notification streams (/@me/streams/notifications) when a User's
// NotificationLog grows.  It is sent by every server's change watcher, so a reader on any server wakes
// whichever server wrote the entry.  It carries no data: the reader re-reads the log.
const TopicNotificationLog = 13

// TopicAccessLog wakes the durable access streams (/@guest/streams/access) when an Identity's AccessLog grows,
// meaning what that Identity may read has changed.  It is addressed by the IDENTITY's ID, is sent by every
// server's change watcher, and carries no data: the reader re-reads the log.
const TopicAccessLog = 14

// TopicConversationLog wakes the durable conversation streams (/@me/streams/conversations) when a User's
// ConversationLog grows, meaning their direct messages changed.  It is addressed by the USER's ID, is sent
// by every server's change watcher, and carries no data: the reader re-reads the log.
const TopicConversationLog = 15
