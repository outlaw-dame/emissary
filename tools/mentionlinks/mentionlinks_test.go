package mentionlinks

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestMark_LinksMentionsFromTags links an @mention to the actor its tag names
func TestMark_LinksMentionsFromTags(t *testing.T) {

	document := streams.NewDocument(mapof.Any{
		"tag": []any{mapof.Any{"type": "Mention", "href": "https://b.example/@bob", "name": "@bob@b.example"}},
	})

	mentions := ForDocument(document)
	require.Len(t, mentions, 1)
	require.Equal(t, "bob@b.example", mentions[0].Acct)

	result := Mark("<p>hi @bob@b.example</p>", mentions)
	require.Equal(t, `<p>hi <span class="h-card"><a href="https://b.example/@bob" class="u-url mention">@<span>bob</span></a></span></p>`, result)
}

// TestMark_NoMentionsIsUnchanged returns content that has no mentions as it came, and never adds markup to a script
func TestMark_NoMentionsIsUnchanged(t *testing.T) {

	require.Equal(t, "<p>plain</p>", Mark("<p>plain</p>", nil))
	require.Equal(t, "", Mark("", ForDocument(streams.NewDocument(mapof.Any{}))))
}
