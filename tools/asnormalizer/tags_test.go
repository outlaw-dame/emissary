package asnormalizer

import (
	"testing"

	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
)

// TestTags_DropsInternalRelAnywhereInTheList refuses a remote tag that carries an internal "--emissary-" rel,
// whether it is the only value or any value in a list.  The loop used Next(), which reads the `next`
// property, so only the first value was ever checked.
func TestTags_DropsInternalRelAnywhereInTheList(t *testing.T) {

	tags := streams.NewDocument([]any{
		mapof.Any{"type": "Hashtag", "name": "#kept", "href": "https://remote.example/tags/kept", "rel": []any{"tag", "nofollow"}},
		mapof.Any{"type": "Hashtag", "name": "#single", "href": "https://remote.example/tags/single", "rel": "--emissary-internal"},
		mapof.Any{"type": "Hashtag", "name": "#first", "href": "https://remote.example/tags/first", "rel": []any{"--emissary-internal", "tag"}},
		mapof.Any{"type": "Hashtag", "name": "#later", "href": "https://remote.example/tags/later", "rel": []any{"tag", "nofollow", "--emissary-internal"}},
		mapof.Any{"type": "Hashtag", "name": "#plain", "href": "https://remote.example/tags/plain"},
	})

	result := Tags(tags)

	names := make([]any, 0, len(result))
	for _, tag := range result {
		names = append(names, tag["name"])
	}

	require.Equal(t, []any{"#kept", "#plain"}, names)
}
