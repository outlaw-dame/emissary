package model

// OriginTypePrimary identifies an original post by an author (not a reply, announce, like, or dislike)
const OriginTypePrimary = "PRIMARY"

// OriginTypeReply identifies a link that was retrieved because of a "Reply" to an existing post
const OriginTypeReply = "REPLY"

// OriginTypeAnnounce identifies a link that was retrieved because of a "Announce" of an existing post
const OriginTypeAnnounce = "ANNOUNCE"

// OriginTypeLike identifies a link that was retrieved because of a "Like" of an existing post
const OriginTypeLike = "LIKE"

// OriginTypeDislike identifies a link that was retrieved because of a "Dislike" of an existing post
const OriginTypeDislike = "DISLIKE"

// OriginTypeTag identifies a post that arrived because the User follows one of its hashtags.  The
// OriginLink names the post's AUTHOR (so the post shows as theirs, never as a relay's boost), and
// NewsItem.MatchedTags names the followed tags.
const OriginTypeTag = "TAG"

// OriginTypeCollection identifies a post that arrived because the User saved a Collection (a publication's
// Recommends list) that features its author.  Like a TAG origin, the OriginLink names the post's AUTHOR,
// and NewsItem.CollectionIDs names the saved Collections that brought it.
const OriginTypeCollection = "COLLECTION"

// IsIndirectOrigin returns TRUE for the origin types that mean "no Following delivered this": a followed
// hashtag or a saved Collection.  A Following always outranks both.
func IsIndirectOrigin(originType string) bool {
	return (originType == OriginTypeTag) || (originType == OriginTypeCollection)
}
