package activitypub_user

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// A remote Delete removes an object from local contexts only when the cached copy names its signer as
// the author.  The same-origin check alone would let any account on a shared server (mastodon.social)
// durably remove any other account's post from every thread here.
func TestIsDeletedByItsAuthor(t *testing.T) {

	const alice = "https://shared.example/users/alice"
	const mallory = "https://shared.example/users/mallory"

	const postID = "https://shared.example/users/alice/statuses/1"

	cached := map[string]streams.Document{
		postID: streams.NewDocument(mapof.Any{"id": postID, "type": "Note", "attributedTo": alice}),
	}

	require.True(t, isDeletedByItsAuthor(cached, postID, alice))
	require.False(t, isDeletedByItsAuthor(cached, postID, mallory), "another account on the same origin")
	require.False(t, isDeletedByItsAuthor(cached, postID, ""))
	require.False(t, isDeletedByItsAuthor(cached, "", alice))

	// An embedded author is read the same way
	cached[postID] = streams.NewDocument(mapof.Any{"id": postID, "attributedTo": mapof.Any{"id": alice, "type": "Person"}})
	require.True(t, isDeletedByItsAuthor(cached, postID, alice))

	// Nothing cached attributes nothing: the item stays listed
	require.False(t, isDeletedByItsAuthor(map[string]streams.Document{}, postID, alice))
	cached[postID] = streams.NewDocument(mapof.Any{"id": postID})
	require.False(t, isDeletedByItsAuthor(cached, postID, alice))
}
