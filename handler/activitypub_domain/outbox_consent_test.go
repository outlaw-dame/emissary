package activitypub_domain

import (
	"testing"

	"github.com/EmissarySocial/emissary/handler/activitypub"
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/rosetta/slice"
	"github.com/stretchr/testify/require"
)

// TestWithholdUnlisted: a row whose author does not consent to search is left out of the outbox page,
// and the page still links to the next one from the last row the query returned, so withholding a
// row never ends the collection early
func TestWithholdUnlisted(t *testing.T) {

	const pageSize = 3

	rows := make([]model.SearchResult, pageSize)

	for index := range rows {
		rows[index] = model.NewSearchResult()
		rows[index].URL = "https://example.com/post"
		rows[index].CreateDate = int64(300 - index)
	}

	// The last row's author does not consent, so FilterConsenting kept only the first two
	allowed := rows[:2]

	values := slice.Map(rows, withholdUnlisted(allowed, mapSearchResult("https://example.com/@search")))
	page := activitypub.CollectionPage("https://example.com/@search/pub/outbox", "https://example.com/@search/pub/outbox", pageSize, values)

	require.Len(t, page.OrderedItems, 2)
	require.Equal(t, "https://example.com/@search/pub/outbox?publishDate=298", page.Next)
}
