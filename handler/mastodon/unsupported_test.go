package mastodon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/toot/txn"
	"github.com/stretchr/testify/require"
)

// TestUnsupportedErrors confirms creating something Emissary lacks is a 422, and asking for one is a 404
func TestUnsupportedErrors(t *testing.T) {

	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(errNotSupported("test", "Filters")))
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(errNoSuch("test", "Poll")))

	// The handlers reach these before any database work, so a nil server factory is enough
	_, err := PostFilter(nil)(model.Authorization{}, txn.PostFilter{})
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))

	_, err = PostFollowRequest_Authorize(nil)(model.Authorization{}, txn.PostFollowRequest_Authorize{})
	require.Equal(t, http.StatusNotFound, derp.ErrorCode(err))

	_, err = PostAccount_Pin(nil)(model.Authorization{}, txn.PostAccount_Pin{})
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
}

// TestPostStatus_RefusesInvalidPolls confirms a post or edit carrying a poll outside the advertised
// limits is refused with a 422 before anything is loaded or saved (a nil server factory is enough)
func TestPostStatus_RefusesInvalidPolls(t *testing.T) {

	invalid := []struct {
		name      string
		options   []string
		expiresIn int
		media     []string
	}{
		{"one choice", []string{"a"}, 3600, nil},
		{"five choices", []string{"a", "b", "c", "d", "e"}, 3600, nil},
		{"blank choice", []string{"a", " "}, 3600, nil},
		{"repeated choice", []string{"Yes", "yes"}, 3600, nil},
		{"too long", []string{"a", strings.Repeat("x", 51)}, 3600, nil},
		{"too short", []string{"a", "b"}, 60, nil},
		{"too long-lived", []string{"a", "b"}, 2629747, nil},
		{"with media", []string{"a", "b"}, 3600, []string{"media"}},
	}

	for _, test := range invalid {

		post := txn.PostStatus{Status: "which?", MediaIDs: test.media}
		post.Poll.Options = test.options
		post.Poll.ExpiresIn = test.expiresIn
		_, err := PostStatus(nil)(model.Authorization{}, post)
		require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err), test.name)

		edit := txn.PutStatus{ID: "x", Status: "which?", MediaIDs: test.media}
		edit.Poll.Options = test.options
		edit.Poll.ExpiresIn = test.expiresIn
		_, err = PutStatus(nil)(model.Authorization{}, edit)
		require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err), test.name)
	}
}

// TestMovedAccount confirms a moved actor points at a placeholder for its new account, and others at nothing
func TestMovedAccount(t *testing.T) {

	require.Nil(t, movedAccount("https://my.example", streams.NewDocument(map[string]any{"id": "https://a.example/users/x"})))
	require.Nil(t, movedAccount("https://my.example", streams.NewDocument(map[string]any{"movedTo": "not a url"})))

	moved := movedAccount("https://my.example", streams.NewDocument(map[string]any{"movedTo": "https://new.example/users/ben"}))
	require.NotNil(t, moved)
	require.Equal(t, "https://new.example/users/ben", moved.URL)
	require.NotEmpty(t, moved.Avatar, "the placeholder carries a default avatar, so apps can decode it")
}
