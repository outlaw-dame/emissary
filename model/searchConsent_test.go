package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// searchConsentStream returns a Stream that is published and visible to anonymous visitors
func searchConsentStream() Stream {
	stream := NewStream()
	stream.PublishDate = time.Now().Add(-time.Hour).Unix()
	stream.DefaultAllow = Permissions{MagicGroupIDAnonymous}
	return stream
}

// TestStreamIsSearchable holds the one rule that both the search index and the robots directive read:
// published, public, and an author who consents (FEP-5feb `indexable`)
func TestStreamIsSearchable(t *testing.T) {

	consenting := &User{IsIndexable: true}
	refusing := &User{IsIndexable: false}

	public := searchConsentStream()
	require.True(t, StreamIsSearchable(&public, consenting))
	require.False(t, StreamIsSearchable(&public, refusing), "an author who turned off isIndexable")
	require.True(t, StreamIsSearchable(&public, nil), "no local author: judged by publication and sharing alone")

	deleted := &User{IsIndexable: true}
	deleted.DeleteDate = time.Now().Unix()
	require.False(t, StreamIsSearchable(&public, deleted), "a deleted author consents to nothing")

	private := searchConsentStream()
	private.DefaultAllow = Permissions{}
	require.False(t, StreamIsSearchable(&private, consenting), "not visible to anonymous visitors")
	require.False(t, StreamIsSearchable(&private, nil))

	unpublished := searchConsentStream()
	unpublished.PublishDate = time.Now().Add(time.Hour).Unix()
	require.False(t, StreamIsSearchable(&unpublished, consenting), "scheduled for later")

	expired := searchConsentStream()
	expired.UnPublishDate = time.Now().Add(-time.Minute).Unix()
	require.False(t, StreamIsSearchable(&expired, consenting), "unpublished")
}

// TestStreamSearchAuthor: only a User's own posts are held to their consent (FEP-5feb covers an
// actor's posts), in each shape outbox content is stored; a website page a User wrote is not
func TestStreamSearchAuthor(t *testing.T) {

	authorID := primitive.NewObjectID()

	// An outbox post, placed by Stream.SetLocationOutbox
	outboxPost := NewStream()
	outboxPost.NavigationID = StreamNavigationProfile
	outboxPost.ParentID = authorID
	outboxPost.AttributedTo.UserID = authorID
	require.Equal(t, authorID, StreamSearchAuthor(&outboxPost))

	// A Qwerty Article inside a collection on the profile (SetLocationChild copies the NavigationID)
	collectionID := primitive.NewObjectID()
	article := NewStream()
	article.NavigationID = StreamNavigationProfile
	article.ParentID = collectionID
	article.ParentIDs = []primitive.ObjectID{collectionID}
	article.AttributedTo.UserID = authorID
	require.Equal(t, authorID, StreamSearchAuthor(&article))

	// A Mastodon API status, which names the User as its parent and sets no NavigationID
	status := NewStream()
	status.ParentID = authorID
	status.AttributedTo.UserID = authorID
	require.Equal(t, authorID, StreamSearchAuthor(&status))

	// A create intent, which also lists the User among its parents
	intent := NewStream()
	intent.ParentID = authorID
	intent.ParentIDs = []primitive.ObjectID{authorID}
	intent.AttributedTo.UserID = authorID
	require.Equal(t, authorID, StreamSearchAuthor(&intent))

	// A top-level website page the admin wrote (SetLocationTop)
	page := NewStream()
	page.NavigationID = page.StreamID.Hex()
	page.AttributedTo.UserID = authorID
	require.True(t, StreamSearchAuthor(&page).IsZero(), "a website page is not held to its author's consent")

	// A child page beneath it
	child := NewStream()
	child.NavigationID = page.StreamID.Hex()
	child.ParentID = page.StreamID
	child.ParentIDs = []primitive.ObjectID{page.StreamID}
	child.AttributedTo.UserID = authorID
	require.True(t, StreamSearchAuthor(&child).IsZero())

	// A theme's startup Stream, which has no author
	startup := NewStream()
	startup.NavigationID = startup.StreamID.Hex()
	require.True(t, StreamSearchAuthor(&startup).IsZero())
}
