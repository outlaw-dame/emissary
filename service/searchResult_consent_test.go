package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestKeepConsentingRows: a row is kept when it names no author or its author consents, and the
// page keeps its order
func TestKeepConsentingRows(t *testing.T) {

	consentingID := primitive.NewObjectID()
	refusingID := primitive.NewObjectID()

	row := func(url string, authorID primitive.ObjectID) model.SearchResult {
		result := model.NewSearchResult()
		result.URL = url
		result.AuthorID = authorID
		return result
	}

	rows := []model.SearchResult{
		row("a", consentingID),
		row("b", refusingID),
		row("c", primitive.NilObjectID), // a website page, a remote row, or an older row
		row("d", consentingID),
	}

	kept := keepConsentingRows(rows, map[primitive.ObjectID]bool{consentingID: true})

	urls := make([]string, 0, len(kept))
	for _, searchResult := range kept {
		urls = append(urls, searchResult.URL)
	}

	require.Equal(t, []string{"a", "c", "d"}, urls)
	require.Len(t, rows, 4, "the caller's slice is not changed")
}

// TestDropNarrowedRows removes the rows of posts whose search scope is narrower than public, in order
func TestDropNarrowedRows(t *testing.T) {

	rows := []model.SearchResult{{URL: "a"}, {URL: "b"}, {URL: "c"}}

	require.Equal(t, rows, dropNarrowedRows(rows, nil))
	require.Equal(t, []model.SearchResult{{URL: "a"}, {URL: "c"}}, dropNarrowedRows(rows, map[string]bool{"b": true}))
	require.Empty(t, dropNarrowedRows(rows, map[string]bool{"a": true, "b": true, "c": true}))
}
