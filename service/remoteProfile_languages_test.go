package service

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
)

// TestReadOutboxActivity_Languages counts the languages of the posts on the outbox pages activity already
// reads, and fetches nothing more than readActiveUntil does
func TestReadOutboxActivity_Languages(t *testing.T) {

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	actorID := "https://remote.social/users/ana"
	outboxURL := actorID + "/outbox"
	firstURL := outboxURL + "?page=true"
	secondURL := outboxURL + "?page=true&max_id=2"
	day := 24 * time.Hour

	post := func(language string, age time.Duration) map[string]any {
		return map[string]any{
			"type":      "Create",
			"published": now.Add(-age).Format(time.RFC3339),
			"object":    map[string]any{"type": "Note", "contentMap": map[string]any{language: "..."}},
		}
	}

	boost := map[string]any{
		"type":      "Announce",
		"published": now.Add(-day).Format(time.RFC3339),
		"object":    map[string]any{"type": "Note", "contentMap": map[string]any{"ja": "..."}}, // someone else's words
	}

	pages := map[string]any{
		outboxURL: map[string]any{"type": "OrderedCollection", "first": firstURL},
		firstURL: map[string]any{"type": "OrderedCollectionPage", "next": secondURL, "orderedItems": []any{
			post("pt-BR", 1*day), post("pt", 2*day), post("en", 3*day), post("pt", 4*day), post("pt", 60*day), boost, actorID + "/statuses/9",
		}},
		secondURL: map[string]any{"type": "OrderedCollectionPage", "orderedItems": []any{post("de", 70*day)}},
	}

	read := func(languages model.RemoteProfileLanguageCounter) (int64, []string) {
		client := &remoteProfileClient{documents: pages}
		actor := streams.NewDocument(map[string]any{
			"id":         actorID,
			"type":       "Person",
			"outbox":     outboxURL,
			"summaryMap": map[string]any{"pt": "Olá"},
		}, streams.WithClient(client))

		if languages != nil {
			languages.AddActor(actor)
		}

		return readOutboxActivity(actor, now, languages), client.loaded
	}

	withoutLanguages, loadedWithout := read(nil)

	languages := model.RemoteProfileLanguageCounter{}
	activeUntil, loadedWith := read(languages)

	// The same answer from the same requests: counting languages costs nothing
	require.Equal(t, withoutLanguages, activeUntil)
	require.Equal(t, loadedWithout, loadedWith)
	require.Equal(t, []string{outboxURL, firstURL}, loadedWith, "the second page is never read once activity is met, and no post link is loaded")

	// Every post on the pages read counts (the one older than the window too), a boost does not, and the
	// actor's own bio counts once
	require.Equal(t, 5, languages["pt"])
	require.Equal(t, 1, languages["en"])
	require.Zero(t, languages["ja"])
	require.Zero(t, languages["de"])
	require.Equal(t, []string{"pt"}, languages.Languages(), "one post in English among five in Portuguese is under the share")
}
