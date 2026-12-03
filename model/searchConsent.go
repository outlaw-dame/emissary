package model

// StreamIsSearchable reports whether a Stream may be offered to search, both in this server's own
// search index and to search engines: it is published, anonymous visitors may view it, and its author,
// when the author is a User of this server, consents to search (`User.IsIndexable`, published as
// Mastodon's `indexable`, FEP-5feb).  A nil author means the Stream has no local author, and it is
// judged by the first two rules alone.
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

	return UserConsentsToSearch(author)
}

// UserConsentsToSearch reports whether a local User's posts may be offered to search.  A deleted
// User consents to nothing.
func UserConsentsToSearch(user *User) bool {
	return user.IsIndexable && (user.DeleteDate == 0)
}
