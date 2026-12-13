package model

import (
	"math"
	"slices"
	"time"

	"github.com/EmissarySocial/emissary/tools/id"
	"github.com/benpate/data/journal"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/sliceof"
	"github.com/benpate/toot/object"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// NewsItem represents a single item in a User's news feed.
// NewsItems are not activities, but are the aggregate result of all activities performed on a single ActivityStreams document.
type NewsItem struct {
	NewsItemID          primitive.ObjectID         `json:"newsItemId"  bson:"_id"`                                   // Unique ID of the NewsItem
	UserID              primitive.ObjectID         `json:"userId"      bson:"userId"`                                // Unique ID of the User who owns this NewsItem
	FollowingID         primitive.ObjectID         `json:"followingId" bson:"followingId,omitempty"`                 // Unique ID of the Following record that generated this NewsItem
	FolderID            primitive.ObjectID         `json:"folderId"    bson:"folderId,omitempty"`                    // Unique ID of the Folder where this NewsItem is stored
	SocialRole          string                     `json:"socialRole"  bson:"socialRole,omitempty"`                  // Role this message plays in social integrations ("Article", "Note", etc)
	Origin              OriginLink                 `json:"origin"      bson:"origin,omitempty"`                      // Link to the original source of this NewsItem (the following and website that originally published it)
	References          sliceof.Object[OriginLink] `json:"references"  bson:"references,omitempty"`                  // Links to other references to this NewsItem - likes, reposts, or comments that informed us of its existence
	PrimaryFollowingIDs []primitive.ObjectID       `json:"primaryFollowingIds" bson:"primaryFollowingIds,omitempty"` // Followings that delivered this post as their own (PRIMARY), in any order: what the Newsfeed segments match
	MatchedTags         sliceof.String             `json:"matchedTags" bson:"matchedTags,omitempty"`                 // Normalized hashtags the User follows that brought this NewsItem ("via #apple"); see TagFollow
	CollectionIDs       sliceof.String             `json:"collectionIds" bson:"collectionIds,omitempty"`             // Ids (owner UserIDs, as hex) of the saved Collections that brought this NewsItem; see SavedCollection
	CollectionCheckDate int64                      `json:"collectionCheckDate" bson:"collectionCheckDate,omitempty"` // Unix epoch SECONDS when the reader last made sure a COLLECTION post still exists and is public
	URL                 string                     `json:"url"         bson:"url"`                                   // URL of this NewsItem
	Context             string                     `json:"context"     bson:"context,omitempty"`                     // The context of this NewsItem (e.g. the conversation thread)
	InReplyTo           string                     `json:"inReplyTo"   bson:"inReplyTo,omitempty"`                   // URL this message is in reply to
	Quote               string                     `json:"quote"       bson:"quote,omitempty"`                       // URL of the post this one quotes (FEP-044f `quote`, a compatible property, or an FEP-dd4b Announce's object)
	QuoteState          string                     `json:"quoteState"  bson:"quoteState,omitempty"`                  // Whether the quoted author consented: one of the QuoteState* values
	QuoteAuthorization  string                     `json:"quoteAuthorization" bson:"quoteAuthorization,omitempty"`   // URL of the FEP-044f stamp this post names, which VerifyQuote checked
	Response            id.Map                     `json:"response"    bson:"response,omitempty"`                    // Map of responses: Like, Dislike, Announce, etc.
	StateID             string                     `json:"stateId"     bson:"stateId"`                               // StateID of this message (UNREAD,READ,MUTED,NEW-REPLIES)
	PublishDate         int64                      `json:"publishDate" bson:"publishDate,omitempty"`                 // Unix epoch SECONDS when this NewsItem was published
	ReadDate            int64                      `json:"readDate"    bson:"readDate"`                              // Unix epoch SECONDS when this NewsItem was read (math.MaxInt64 = unread).
	Rank                int64                      `json:"rank"        bson:"rank"`                                  // Sort rank for this message (publishDate * 1000 + sequence number)

	journal.Journal `json:"-" bson:",inline"`
}

// NewNewsItem returns a fully initialized NewsItem record
func NewNewsItem() NewsItem {
	return NewsItem{
		NewsItemID: primitive.NewObjectID(),
		Origin:     NewOriginLink(),
		References: sliceof.NewObject[OriginLink](),
		Response:   id.NewMap(),
		StateID:    NewsItemStateUnread,
		ReadDate:   math.MaxInt64,
	}
}

// NewsItemFields returns the database fields required to populate a NewsItem
func NewsItemFields() []string {
	return []string{"_id", "userId", "socialRole", "origin", "url", "folderId", "matchedTags", "collectionIds", "collectionCheckDate", "publishDate", "rank", "response", "stateId", "readDate", "quote", "quoteState", "quoteAuthorization", "createDate", "updateDate"}
}

// Fields returns the database fields required to populate a NewsItem
func (newsItem NewsItem) Fields() []string {
	return NewsItemFields()
}

/******************************************
 * data.Object Interface
 ******************************************/

// ID returns the primary key of this NewsItem, as a string
func (newsItem NewsItem) ID() string {
	return newsItem.NewsItemID.Hex()
}

// MessageID returns the NewsItemID for backwards compatibility with the original Message object.
// deprecated: Please use NewsItemID instead.
func (newsItem NewsItem) MessageID() primitive.ObjectID {
	return newsItem.NewsItemID
}

/******************************************
 * AccessLister Interface
 ******************************************/

// State returns the current state of this NewsItem.
// It is part of the AccessLister interface
func (newsItem *NewsItem) State() string {
	return "default"
}

// IsAuthor returns TRUE if the provided UserID the author of this NewsItem
// It is part of the AccessLister interface
func (newsItem *NewsItem) IsAuthor(authorID primitive.ObjectID) bool {
	return false
}

// IsMyself returns TRUE if this object directly represents the provided UserID
// It is part of the AccessLister interface
func (newsItem *NewsItem) IsMyself(userID primitive.ObjectID) bool {
	return !userID.IsZero() && newsItem.UserID == userID
}

// RolesToGroupIDs returns a slice of Group IDs that grant access to any of the requested roles.
// It is part of the AccessLister interface
func (newsItem *NewsItem) RolesToGroupIDs(roleIDs ...string) Permissions {
	return defaultRolesToGroupIDs(newsItem.UserID, roleIDs...)
}

// RolesToPrivilegeIDs returns a slice of Product IDs that grant access to any of the requested roles.
// It is part of the AccessLister interface
func (newsItem *NewsItem) RolesToPrivilegeIDs(roleIDs ...string) Permissions {
	return NewPermissions()
}

/******************************************
 * Read-only Methods
 ******************************************/

// RankSeconds returns the rank of this NewsItem in seconds (ignoring milliseconds)
func (newsItem NewsItem) RankSeconds() int64 {
	return newsItem.Rank / 1000
}

// IsRead returns TRUE if this message has a valid ReadDate
func (newsItem NewsItem) IsRead() bool {
	return newsItem.ReadDate < math.MaxInt64
}

// NotRead returns TRUE if this message does not have a valid ReadDate
func (newsItem NewsItem) NotRead() bool {
	return newsItem.ReadDate == math.MaxInt64
}

// IsFromTag returns TRUE if a followed hashtag, and nothing else, brought this NewsItem: its origin is
// still TAG, so no followed source has delivered it since
func (newsItem NewsItem) IsFromTag() bool {
	return newsItem.Origin.Type == OriginTypeTag
}

// IsFromCollection returns TRUE if a saved Collection, and no followed source, brought this NewsItem: its
// origin is still COLLECTION.  A followed hashtag that arrived later adds its name but does not change that.
func (newsItem NewsItem) IsFromCollection() bool {
	return newsItem.Origin.Type == OriginTypeCollection
}

// IsIndirect returns TRUE if no Following delivered this NewsItem: only a followed hashtag or a saved
// Collection did.  The first Following to deliver it takes the item over.
func (newsItem NewsItem) IsIndirect() bool {
	return IsIndirectOrigin(newsItem.Origin.Type)
}

// HasResponse returns TRUE if the User has responded to this NewsItem (liked, disliked, or boosted it)
func (newsItem NewsItem) HasResponse() bool {

	for _, responseID := range newsItem.Response {
		if !responseID.IsZero() {
			return true
		}
	}

	return false
}

// IsLiked returns TRUE if this message has been "Liked" by the recipient
func (newsItem NewsItem) IsLiked() bool {
	return !newsItem.Response[vocab.ActivityTypeLike].IsZero()
}

// IsDisliked returns TRUE if this message has been "Disliked" by the recipient
func (newsItem NewsItem) IsDisliked() bool {
	return !newsItem.Response[vocab.ActivityTypeDislike].IsZero()
}

// IsAnnounced returns TRUE if this message has been "Announced" by the recipient
func (newsItem NewsItem) IsAnnounced() bool {
	return !newsItem.Response[vocab.ActivityTypeAnnounce].IsZero()
}

/******************************************
 * Write Methods
 ******************************************/

// SetState implements the model.StateSetter interface, and
// updates the newsItem.StateID by wrapping the MarkXXX() methods.
// This method is primarily used by HTML templates in the
// build pipeline.  Services and handlers written in Go should
// probably use MarkRead(), MarkUnread(), etc. directly.
func (newsItem *NewsItem) SetState(stateID string) {

	switch stateID {

	case NewsItemStateRead:
		newsItem.MarkRead()

	case NewsItemStateUnread:
		newsItem.MarkUnread()

	case NewsItemStateMuted:
		newsItem.MarkMuted()

	case NewsItemStateUnmuted:
		newsItem.MarkUnmuted()

	case NewsItemStateNewReplies:
		newsItem.MarkNewReplies()
	}
}

// MarkRead sets the stateID of this NewsItem to "READ".
// If the ReadDate is not already set, then it is set to the current time.
// This function returns TRUE if the value was changed
func (newsItem *NewsItem) MarkRead() bool {

	// If the message stateID is already "READ" then there's nothing more to do
	if newsItem.StateID == NewsItemStateRead {
		return false
	}

	// "MUTED" is like "READ" but even more.  So don't go backwards from "MUTED"
	if newsItem.StateID == NewsItemStateMuted {
		return false
	}

	// Update the stateID to "READ"
	newsItem.StateID = NewsItemStateRead

	// Set the ReadDate if it is not already set
	if newsItem.ReadDate == math.MaxInt64 {
		newsItem.ReadDate = time.Now().Unix()
	}

	return true
}

// MarkUnmuted clears the "MUTED" state from this NewsItem.
func (newsItem *NewsItem) MarkUnmuted() bool {

	// If the status is anything but "MUTED" then there's nothing to do.
	if newsItem.StateID != NewsItemStateMuted {
		return false
	}

	// Update the stateID to "READ"
	newsItem.StateID = NewsItemStateRead

	// Set the ReadDate if it is not already set
	if newsItem.ReadDate == math.MaxInt64 {
		newsItem.ReadDate = time.Now().Unix()
	}

	return true
}

// MarkUnread sets the stateID of this NewsItem to "UNREAD"
// ReadDate is cleared to MaxInt64
// This function returns TRUE if the value was  changed
func (newsItem *NewsItem) MarkUnread() bool {

	// If the stateID is already "UNREAD" then no change is necessary.
	if newsItem.StateID == NewsItemStateUnread {
		return false
	}

	// Update the stateID and clear the ReadDate
	newsItem.StateID = NewsItemStateUnread
	newsItem.ReadDate = math.MaxInt64
	return true
}

// MarkMuted sets the stateID of this NewsItem to "MUTED"
// This function returns TRUE if the value was  changed
func (newsItem *NewsItem) MarkMuted() bool {

	// If the stateID is already "MUTED" then no change is necessary
	if newsItem.StateID == NewsItemStateMuted {
		return false
	}

	// Update the stateID to "MUTED"
	newsItem.StateID = NewsItemStateMuted
	return true
}

// MarkNewReplies sets the stateID of this NewsItem to "NEW-REPLIES"
// ReadDate is cleared to MaxInt64
// This function returns TRUE if the value was  changed
func (newsItem *NewsItem) MarkNewReplies() bool {

	// If the stateID is already "NEW-REPLIES" then no change is necessary
	if newsItem.StateID == NewsItemStateNewReplies {
		return false
	}

	// If the stateID is "MUTED" then do not update this message
	if newsItem.StateID == NewsItemStateMuted {
		return false
	}

	// If the stateID is "UNREAD" then new replies have no affect.  It's still "UNREAD"
	// even though it's received new replies.
	if newsItem.StateID == NewsItemStateUnread {
		return false
	}

	// Basically, this state change only works when the stateID is "READ"
	// If so, update to "NEW-REPLIES" stateID and clear the ReadDate
	newsItem.StateID = NewsItemStateNewReplies
	newsItem.ReadDate = math.MaxInt64
	return true
}

// AddReference adds a new reference to this message, while attempting to prevent duplicates.
// It returns TRUE if the message has been updated.
func (newsItem *NewsItem) AddReference(reference OriginLink) bool {

	// If this reference is already in the list, then don't add it again.
	if newsItem.Origin.Equals(reference) {
		return false
	}

	// Same for the list of references.. if it's already in the list, then don't add it again.
	for _, existing := range newsItem.References {
		if existing.Equals(reference) {
			return false
		}
	}

	// Otherwise, we're going to change the object.

	// if there IS NO origin already, then let's add it now.
	if newsItem.Origin.IsEmpty() {
		newsItem.Origin = reference
	}

	// And append the origin to the Reference list
	newsItem.References = append(newsItem.References, reference)

	// Remember every Following that delivered this post as its own, whichever reference arrived first, so a
	// publication's post is in Subscriptions even when a friend's boost of it arrived before it did
	if (reference.Type == OriginTypePrimary) && !reference.FollowingID.IsZero() && !slices.Contains(newsItem.PrimaryFollowingIDs, reference.FollowingID) {
		newsItem.PrimaryFollowingIDs = append(newsItem.PrimaryFollowingIDs, reference.FollowingID)
	}

	// If the Origin is a reply, then (try to) mark the message as a new reply
	if reference.Type == OriginTypeReply {
		newsItem.MarkNewReplies()
	}

	// Sucsess!!
	return true
}

// AddMatchedTags adds followed hashtag values to this NewsItem, each once, and returns TRUE if any was new
func (newsItem *NewsItem) AddMatchedTags(values ...string) bool {

	changed := false

	for _, value := range values {

		if value == "" || newsItem.MatchedTags.Contains(value) {
			continue
		}

		newsItem.MatchedTags = append(newsItem.MatchedTags, value)
		changed = true
	}

	return changed
}

// RemoveMatchedTag removes one followed hashtag value from this NewsItem, and returns TRUE if it was there
func (newsItem *NewsItem) RemoveMatchedTag(value string) bool {

	result := make(sliceof.String, 0, len(newsItem.MatchedTags))

	for _, existing := range newsItem.MatchedTags {
		if existing != value {
			result = append(result, existing)
		}
	}

	changed := len(result) != len(newsItem.MatchedTags)
	newsItem.MatchedTags = result
	return changed
}

// NewsItemMaxCollectionIDs is the most saved Collection ids one NewsItem remembers.  A User may save up to
// 1000 Collections (service.SavedCollectionMaxPerUser, which a test keeps at or below this), so the list can
// never be full while a Collection that names the post is missing from it.  If it were, taking that Collection
// off the feed would find nothing to remove.  The list only grows as far as the User's saves actually name the
// same post, so the high bound costs nothing for an ordinary item.
const NewsItemMaxCollectionIDs = 1000

// AddCollectionIDs adds saved Collection ids to this NewsItem, each once, up to NewsItemMaxCollectionIDs, and
// returns TRUE if any was new
func (newsItem *NewsItem) AddCollectionIDs(values ...string) bool {

	changed := false

	for _, value := range values {

		if value == "" || newsItem.CollectionIDs.Contains(value) {
			continue
		}

		if len(newsItem.CollectionIDs) >= NewsItemMaxCollectionIDs {
			break
		}

		newsItem.CollectionIDs = append(newsItem.CollectionIDs, value)
		changed = true
	}

	return changed
}

// RemoveCollectionID removes one saved Collection id from this NewsItem, and returns TRUE if it was there
func (newsItem *NewsItem) RemoveCollectionID(value string) bool {

	result := make(sliceof.String, 0, len(newsItem.CollectionIDs))

	for _, existing := range newsItem.CollectionIDs {
		if existing != value {
			result = append(result, existing)
		}
	}

	changed := len(result) != len(newsItem.CollectionIDs)
	newsItem.CollectionIDs = result
	return changed
}

/******************************************
 * Mastodon API
 ******************************************/

// Toot returns this NewsItem as a Mastodon-API Status.
//
// The Account is built from the item's Origin (the followed actor). Content is
// left empty because a NewsItem does not store the post body -- the timeline
// handler is expected to fill it in from the ActivityStream cache. Without a
// valid Account the whole Status fails to decode in the client, so this must
// always return one.
func (newsItem NewsItem) Toot(host string) object.Status {

	// PublishDate is the post's own time (Unix SECONDS); fall back to the ingest
	// time when it is missing.
	published := time.Unix(newsItem.PublishDate, 0)
	if newsItem.PublishDate == 0 {
		published = time.UnixMilli(newsItem.CreateDate)
	}

	return object.Status{
		ID:               newsItem.NewsItemID.Hex(),
		URI:              newsItem.URL,
		URL:              newsItem.URL,
		CreatedAt:        MastodonDate(published),
		Visibility:       "public",
		Favourited:       newsItem.IsLiked(),
		Reblogged:        newsItem.IsAnnounced(),
		Account:          RemoteActorAccount(newsItem.Origin.URL, newsItem.Origin.Label, newsItem.Origin.IconURL, time.Time{}, host),
		MediaAttachments: []object.MediaAttachment{},
	}
}

// GetRank returns the sort rank of this NewsItem
func (newsItem NewsItem) GetRank() int64 {
	return newsItem.Rank
}
