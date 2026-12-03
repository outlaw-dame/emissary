package model

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
