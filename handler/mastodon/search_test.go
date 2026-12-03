package mastodon

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"go.mongodb.org/mongo-driver/bson/primitive"

	"github.com/stretchr/testify/require"
)

// TestSearchWindow confirms client paging values are clamped to Mastodon's documented range
func TestSearchWindow(t *testing.T) {

	tests := []struct {
		name           string
		limit          int64
		offset         int
		expectedLimit  int64
		expectedOffset int
	}{
		{"defaults when unset", 0, 0, searchDefaultLimit, 0},
		{"negative limit uses the default", -5, 0, searchDefaultLimit, 0},
		{"limit within range is kept", 10, 0, 10, 0},
		{"limit above the maximum is capped", 500, 0, searchMaxLimit, 0},
		{"negative offset becomes zero", 10, -3, 10, 0},
		{"offset is kept", 10, 20, 10, 20},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			limit, offset := searchWindow(test.limit, test.offset)
			require.Equal(t, test.expectedLimit, limit)
			require.Equal(t, test.expectedOffset, offset)
		})
	}
}

// TestSearchStatuses_AuthorConsent: a status found by search is shown only while its local author
// consents to search now, read from the batch of consenting authors, and a Stream with no local
// author is not held to it
func TestSearchStatuses_AuthorConsent(t *testing.T) {

	consentingID := primitive.NewObjectID()
	refusingID := primitive.NewObjectID()

	outboxPost := func(authorID primitive.ObjectID) model.Stream {
		stream := model.NewStream()
		stream.NavigationID = model.StreamNavigationProfile
		stream.ParentID = authorID
		stream.AttributedTo.UserID = authorID
		return stream
	}

	streams := []model.Stream{outboxPost(consentingID), outboxPost(refusingID), outboxPost(consentingID), model.NewStream(), model.NewStream()}
	// streams[3] has no local author
	// streams[4] is a website page the refusing User wrote
	streams[4].NavigationID = streams[4].StreamID.Hex()
	streams[4].AttributedTo.UserID = refusingID

	// One batch names each author whose consent applies, and never a website page's
	require.ElementsMatch(t, []primitive.ObjectID{consentingID, refusingID, consentingID}, searchAuthorIDs(streams))

	consenting := map[primitive.ObjectID]bool{consentingID: true}

	require.True(t, authorConsentsToSearch(&streams[0], consenting))
	require.False(t, authorConsentsToSearch(&streams[1], consenting), "an author who turned off isIndexable is skipped")
	require.True(t, authorConsentsToSearch(&streams[3], consenting), "no local author")
	require.True(t, authorConsentsToSearch(&streams[4], consenting), "a website page is not held to its author's consent")
	require.False(t, authorConsentsToSearch(&streams[0], map[primitive.ObjectID]bool{}), "an author missing from the batch is skipped")
}
