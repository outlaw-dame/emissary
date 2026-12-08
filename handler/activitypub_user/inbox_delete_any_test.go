package activitypub_user

import (
	"testing"

	"github.com/benpate/derp"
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

// TestDeletedQuoteStamp lets an actor revoke only its own stamps.  One origin hosts many accounts, so the
// origin alone would let any of them revoke another's.
func TestDeletedQuoteStamp(t *testing.T) {

	const alice = "https://shared.example/@alice"
	const mallory = "https://shared.example/@mallory"
	const stamp = alice + "/pub/quoteAuthorizations/1"

	embedded := func(actor string, overrides mapof.Any) streams.Document {
		object := mapof.Any{"id": stamp, "type": "QuoteAuthorization", "attributedTo": alice}
		for key, value := range overrides {
			object[key] = value
		}
		return streams.NewDocument(mapof.Any{"type": "Delete", "actor": actor, "object": object})
	}

	named := func(actor string, object string) streams.Document {
		return streams.NewDocument(mapof.Any{"type": "Delete", "actor": actor, "object": object})
	}

	t.Run("The author deletes an embedded stamp", func(t *testing.T) {
		id, isEmbedded, err := deletedQuoteStamp(embedded(alice, nil))
		require.NoError(t, err)
		require.True(t, isEmbedded)
		require.Equal(t, stamp, id)
	})

	t.Run("Another account on the same origin cannot delete it", func(t *testing.T) {
		_, _, err := deletedQuoteStamp(embedded(mallory, nil))
		require.Error(t, err)
		require.Equal(t, 403, derp.ErrorCode(err))
	})

	t.Run("Writing the sender into attributedTo does not make a stamp the sender's", func(t *testing.T) {
		_, _, err := deletedQuoteStamp(embedded(mallory, mapof.Any{"attributedTo": mallory}))
		require.Error(t, err, "the URL still sits under alice")
	})

	t.Run("A stamp that names another author is not the sender's", func(t *testing.T) {
		_, _, err := deletedQuoteStamp(embedded(alice, mapof.Any{"attributedTo": mallory}))
		require.Error(t, err)
	})

	t.Run("A stamp named by its URL counts for its own actor only", func(t *testing.T) {
		id, isEmbedded, err := deletedQuoteStamp(named(alice, stamp))
		require.NoError(t, err)
		require.False(t, isEmbedded)
		require.Equal(t, stamp, id)

		id, _, err = deletedQuoteStamp(named(mallory, stamp))
		require.NoError(t, err, "a URL that is not the sender's is some other object, and is handled as any Delete")
		require.Empty(t, id)
	})

	t.Run("A URL that only starts like the actor's is not under it", func(t *testing.T) {
		id, _, err := deletedQuoteStamp(named(alice, "https://shared.example/@alice2/pub/quoteAuthorizations/1"))
		require.NoError(t, err)
		require.Empty(t, id)
	})

	t.Run("Any other Delete is not a stamp", func(t *testing.T) {
		id, _, err := deletedQuoteStamp(named(alice, "https://shared.example/@alice/statuses/1"))
		require.NoError(t, err)
		require.Equal(t, "https://shared.example/@alice/statuses/1", id, "it is under the actor, so the NewsFeed update runs and matches nothing")
		id, _, err = deletedQuoteStamp(named("", stamp))
		require.NoError(t, err)
		require.Empty(t, id)
	})
}
