package model

import (
	"github.com/benpate/data/journal"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Bookmark is a private "save for later" mark that a local User places on a post.  It is never
// published to ActivityPub, and is keyed by the post's own URL so it works for any post the User
// can see: one in their feed, on their own site, or on a remote profile.
type Bookmark struct {
	BookmarkID primitive.ObjectID `bson:"_id"`                // Unique ID for this bookmark
	UserID     primitive.ObjectID `bson:"userId"`             // Owner (local User)
	URL        string             `bson:"url"`                // ActivityPub URL of the bookmarked post
	Kind       string             `bson:"kind,omitempty"`     // BookmarkKindArticle or BookmarkKindNote, once the snapshot is taken; empty until then
	Snapshot   BookmarkSnapshot   `bson:"snapshot,omitempty"` // Plain-text copy of the post, taken after it was saved, so the list survives the post going away
	Status     string             `bson:"status,omitempty"`   // Empty while the post loads, or BookmarkStatusGone / BookmarkStatusHidden when it no longer can

	journal.Journal `json:"-" bson:",inline"`
}

// NewBookmark returns a fully initialized Bookmark object
func NewBookmark() Bookmark {
	return Bookmark{
		BookmarkID: primitive.NewObjectID(),
	}
}

/******************************************
 * data.Object Interface
 ******************************************/

// ID returns a string representation of the Bookmark's unique id.
func (bookmark Bookmark) ID() string {
	return bookmark.BookmarkID.Hex()
}

// Bookmark kinds.  The Newsfeed's Saved segment lists articles; a profile's Bookmarks tab lists both.
const (
	BookmarkKindArticle = "article"
	BookmarkKindNote    = "note"
)

// Bookmark statuses.  Neither Mastodon nor Bluesky keeps a copy of a saved post: Mastodon drops one
// that is gone without a word, and Bluesky's app drops one the reader has blocked.  A Bookmark keeps
// its snapshot and says why the original is unavailable, so nothing vanishes from the list.
const (
	// BookmarkStatusGone means the post's server answered that it no longer exists (404 or 410)
	BookmarkStatusGone = "gone"

	// BookmarkStatusHidden means the post can no longer be shown to this User: their own rules
	// refuse it, or its server refuses them
	BookmarkStatusHidden = "hidden"
)

// BookmarkSnapshot is a plain-text copy of a saved post.  Every field is text or an http(s) URL, and
// none of it is ever rendered as HTML.
type BookmarkSnapshot struct {
	Title      string `bson:"title,omitempty"`      // The post's name, if it has one (an Article's title)
	Summary    string `bson:"summary,omitempty"`    // The post's summary, or the start of its text, as plain text
	AuthorName string `bson:"authorName,omitempty"` // Display name of the post's author
	AuthorURL  string `bson:"authorUrl,omitempty"`  // Profile URL of the post's author
	ImageURL   string `bson:"imageUrl,omitempty"`   // The post's first image
	Published  int64  `bson:"published,omitempty"`  // Unix epoch SECONDS when the post was published
	Updated    int64  `bson:"updated,omitempty"`    // Unix epoch SECONDS when the post was last edited, as of the snapshot
	TakenDate  int64  `bson:"takenDate,omitempty"`  // Unix epoch SECONDS when this snapshot was taken
}

// IsArticle returns TRUE for a saved long-form article
func (bookmark Bookmark) IsArticle() bool {
	return bookmark.Kind == BookmarkKindArticle
}

// IsUnavailable returns TRUE when the original post can no longer be shown, and only the snapshot remains
func (bookmark Bookmark) IsUnavailable() bool {
	return bookmark.Status != ""
}
