package service

import (
	"strconv"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
)

// TestReadActiveUntil reads an outbox's newest pages for posts (Create) and boosts (Announce) within the
// last 45 days, as Damon set the rule on 2026-12-01
func TestReadActiveUntil(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	actorID := "https://remote.social/users/active"
	outboxURL := actorID + "/outbox"
	firstURL := outboxURL + "?page=true"
	secondURL := outboxURL + "?page=true&max_id=2"
	day := 24 * time.Hour

	activity := func(kind string, age time.Duration) map[string]any {
		return map[string]any{"type": kind, "published": now.Add(-age).Format(time.RFC3339)}
	}

	read := func(pages map[string]any) (int64, []string) {
		client := &remoteProfileClient{documents: pages}
		actor := streams.NewDocument(map[string]any{"id": actorID, "type": "Person", "outbox": outboxURL}, streams.WithClient(client))
		return readActiveUntil(actor, now), client.loaded
	}

	until := func(dates ...time.Duration) int64 {
		return now.Add(-dates[0]).Unix() + int64(model.RemoteProfileActiveWindow/time.Second)
	}

	// Two posts on the first page: active from the older one, and the second page is never read
	activeUntil, loaded := read(map[string]any{
		outboxURL: map[string]any{"type": "OrderedCollection", "first": firstURL},
		firstURL: map[string]any{"type": "OrderedCollectionPage", "next": secondURL, "orderedItems": []any{
			activity("Create", 1*day), activity("Create", 3*day),
		}},
	})
	require.Equal(t, until(3*day), activeUntil)
	require.Equal(t, []string{outboxURL, firstURL}, loaded)

	// One post per page: the second page is read for the second post
	activeUntil, _ = read(map[string]any{
		outboxURL: map[string]any{"type": "OrderedCollection", "first": firstURL},
		firstURL:  map[string]any{"type": "OrderedCollectionPage", "next": secondURL, "orderedItems": []any{activity("Create", 1*day)}},
		secondURL: map[string]any{"type": "OrderedCollectionPage", "orderedItems": []any{activity("Create", 20*day)}},
	})
	require.Equal(t, until(20*day), activeUntil)

	// Four boosts are enough without a second post
	activeUntil, _ = read(map[string]any{
		outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			activity("Create", 2*day), activity("Announce", 3*day), activity("Announce", 4*day), activity("Announce", 5*day), activity("Announce", 6*day),
		}},
	})
	require.Equal(t, until(6*day), activeUntil)

	refusals := map[string]map[string]any{
		"one post and three boosts": {outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			activity("Create", 1*day), activity("Announce", 1*day), activity("Announce", 2*day), activity("Announce", 3*day),
		}}},
		"a second post 46 days ago": {outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			activity("Create", 1*day), activity("Create", 46*day),
		}}},
		"posts dated in the future": {outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			activity("Create", -30*day), activity("Create", -10*time.Minute),
		}}},
		"posts given as bare links": {outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			actorID + "/statuses/1", actorID + "/statuses/2",
		}}},
		"undated posts": {outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			map[string]any{"type": "Create"}, map[string]any{"type": "Create"},
		}}},
		"likes are not activity": {outboxURL: map[string]any{"type": "OrderedCollection", "orderedItems": []any{
			activity("Like", 1*day), activity("Like", 2*day), activity("Like", 3*day), activity("Like", 4*day),
		}}},
		"no outbox": {},
	}

	for name, pages := range refusals {
		activeUntil, loaded = read(pages)
		require.Zero(t, activeUntil, name)

		// A bare link is never loaded
		for _, url := range loaded {
			require.Contains(t, []string{outboxURL, firstURL, secondURL}, url, name)
		}
	}

	// A page on another host is never read, and paging stops at remoteProfileOutboxPages
	pages := map[string]any{
		outboxURL: map[string]any{"type": "OrderedCollection", "first": "https://evil.example/outbox?page=1"},
	}
	activeUntil, loaded = read(pages)
	require.Zero(t, activeUntil)
	require.NotContains(t, loaded, "https://evil.example/outbox?page=1")

	pages = map[string]any{outboxURL: map[string]any{"type": "OrderedCollection", "first": outboxURL + "?page=0"}}
	for index := range 10 {
		pageURL := outboxURL + "?page=" + strconv.Itoa(index)
		pages[pageURL] = map[string]any{"type": "OrderedCollectionPage", "next": outboxURL + "?page=" + strconv.Itoa(index+1), "orderedItems": []any{activity("Announce", 1*day)}}
	}
	activeUntil, loaded = read(pages)
	require.Zero(t, activeUntil, "three boosts in three pages")
	require.Len(t, loaded, 1+remoteProfileOutboxPages, "the outbox and three pages, no more")
}
