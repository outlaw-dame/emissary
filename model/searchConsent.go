package model

import (
	"slices"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// StreamNavigationProfile is the NavigationID of every Stream that lives in a User's outbox, and of
// every Stream beneath one (Stream.SetLocationOutbox sets it, and SetLocationChild copies it down)
const StreamNavigationProfile = "profile"

// StreamIsSearchable reports whether a Stream may be offered to search, both in this server's own
// search index and to search engines: it is published, anonymous visitors may view it, and, when it is
// one of a User's own posts (StreamSearchAuthor), that User consents to search (`User.IsIndexable`,
// published as Mastodon's `indexable`, FEP-5feb) and the Stream's own search scope (FEP-268d
// `searchableBy`, StreamSearchScopeAllowsPublic) does not narrow it.  A nil author means no author's consent applies,
// and the Stream is judged by the first two rules alone; callers pass nil for a Stream whose
// StreamSearchAuthor is zero.
func StreamIsSearchable(stream *Stream, author *User) bool {

	if !stream.IsPublished() {
		return false
	}

	if !stream.DefaultAllowAnonymous() {
		return false
	}

	if author == nil {
		return true
	}

	return UserConsentsToSearch(author) && StreamSearchScopeAllowsPublic(stream)
}

// StreamSearchAuthor returns the local User whose search consent governs a Stream, or a zero ID when
// none does.  FEP-5feb's `indexable` covers an actor's own posts, so only a Stream that is outbox
// content is held to its author's consent (StreamIsOutboxContent); a website page keeps the rule it
// always had, even when a User wrote it.
func StreamSearchAuthor(stream *Stream) primitive.ObjectID {

	if StreamIsOutboxContent(stream) {
		return stream.AttributedTo.UserID
	}

	return primitive.NilObjectID
}

// StreamIsOutboxContent reports whether a Stream is one of its author's own posts: it lives in a
// User's outbox, directly or beneath an outbox Stream (a Qwerty Article in a collection on the
// profile).  Three shapes are on disk, and each counts:
//
//   - NavigationID "profile", which Stream.SetLocationOutbox writes and SetLocationChild copies to
//     every descendant;
//   - ParentID equal to the author's UserID, which the Mastodon API and the create intent write
//     without setting a NavigationID;
//   - the author's UserID among ParentIDs, which the create intent and upgrade slot 21 write.
//
// A website page has a Stream's ID (or nothing) as its parent and its top Stream's ID as its
// NavigationID, so it never matches.
func StreamIsOutboxContent(stream *Stream) bool {

	if stream.NavigationID == StreamNavigationProfile {
		return true
	}

	authorID := stream.AttributedTo.UserID

	if authorID.IsZero() {
		return false
	}

	if stream.ParentID == authorID {
		return true
	}

	return slices.Contains(stream.ParentIDs, authorID)
}

// StreamOutboxContentFields names the Stream fields that StreamIsOutboxContent reads, with the URL,
// for queries that project only what the rule needs
func StreamOutboxContentFields() []string {
	return []string{"url", "navigationId", "parentId", "parentIds", "attributedTo"}
}

// UserConsentsToSearch reports whether a local User's posts may be offered to search.  A deleted
// User consents to nothing.
func UserConsentsToSearch(user *User) bool {
	return user.IsIndexable && (user.DeleteDate == 0)
}
