package service

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// tagItem returns a NewsItem that only a followed hashtag brought
func tagItem(author string, values ...string) model.NewsItem {
	result := model.NewNewsItem()
	result.URL = "https://remote.example.com/notes/1"
	result.AddReference(model.OriginLink{Type: model.OriginTypeTag, URL: author})
	result.MatchedTags = values
	return result
}

// TestMergeNewsItem_FollowedSourceAdoptsTagItem makes the first Following to deliver a tag's item its
// origin, so unfollowing the tag no longer removes it, and keeps the matched tags
func TestMergeNewsItem_FollowedSourceAdoptsTagItem(t *testing.T) {

	previous := tagItem("https://remote.example.com/@author", "apple")

	followingID := primitive.NewObjectID()
	arriving := model.NewNewsItem()
	arriving.FollowingID = followingID
	arriving.AddReference(model.OriginLink{Type: model.OriginTypePrimary, FollowingID: followingID, URL: "https://remote.example.com/@author"})

	require.Equal(t, newsItemOriginAdded, mergeNewsItem(&previous, arriving))
	require.False(t, previous.IsFromTag())
	require.Equal(t, followingID, previous.FollowingID)
	require.Equal(t, model.OriginTypePrimary, previous.Origin.Type)
	require.Equal(t, []string{"apple"}, []string(previous.MatchedTags))
}

// TestMergeNewsItem_TagOnlyAddsItsName adds a newly matched tag to an existing item, never a reference,
// and never changes a followed source's origin
func TestMergeNewsItem_TagOnlyAddsItsName(t *testing.T) {

	followingID := primitive.NewObjectID()
	previous := model.NewNewsItem()
	previous.FollowingID = followingID
	previous.AddReference(model.OriginLink{Type: model.OriginTypeAnnounce, FollowingID: followingID, URL: "https://remote.example.com/@booster"})
	previous.MarkRead()

	require.Equal(t, newsItemTagsAdded, mergeNewsItem(&previous, tagItem("https://remote.example.com/@author", "apple")))
	require.Equal(t, newsItemUnchanged, mergeNewsItem(&previous, tagItem("https://remote.example.com/@author", "apple")))

	require.Equal(t, model.OriginTypeAnnounce, previous.Origin.Type)
	require.Len(t, previous.References, 1)
	require.Equal(t, []string{"apple"}, []string(previous.MatchedTags))
	require.Equal(t, model.NewsItemStateRead, previous.StateID, "a tag never marks an item unread again")
}

// TestTagFanOutValues pins which posts reach tag followers, and with which tags
func TestTagFanOutValues(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

	post := func(documentType string, to []any, cc []any, published time.Time, tags ...string) streams.Document {

		tagValues := make([]any, 0, len(tags))

		for _, tag := range tags {
			tagValues = append(tagValues, map[string]any{vocab.PropertyType: vocab.LinkTypeHashtag, vocab.PropertyName: tag})
		}

		return streams.NewDocument(map[string]any{
			vocab.PropertyID:        "https://remote.example.com/notes/1",
			vocab.PropertyType:      documentType,
			vocab.PropertyTo:        to,
			vocab.PropertyCC:        cc,
			vocab.PropertyPublished: published.Format(time.RFC3339),
			vocab.PropertyTag:       tagValues,
		})
	}

	public := []any{vocab.NamespaceActivityStreamsPublic}
	followers := []any{"https://remote.example.com/@author/followers"}
	recent := now.Add(-time.Hour)

	require.Equal(t, []string{"apple", "cafe"}, TagFanOutValues(post("Note", public, followers, recent, "#Apple", "#Café", "#apple", "#2026"), now, tagFanOutMaxAge))
	require.Equal(t, []string{"apple"}, TagFanOutValues(post("Article", []any{"as:Public"}, nil, recent, "#apple"), now, tagFanOutMaxAge))

	require.Empty(t, TagFanOutValues(post("Note", followers, public, recent, "#apple"), now, tagFanOutMaxAge), "unlisted")
	require.Empty(t, TagFanOutValues(post("Note", followers, nil, recent, "#apple"), now, tagFanOutMaxAge), "followers-only")
	require.Empty(t, TagFanOutValues(post("Note", public, nil, now.Add(-49*time.Hour), "#apple"), now, tagFanOutMaxAge), "too old")
	require.Empty(t, TagFanOutValues(post("Announce", public, nil, recent, "#apple"), now, tagFanOutMaxAge), "a boost")
	require.Empty(t, TagFanOutValues(post("Note", public, nil, time.Time{}, "#apple"), now, tagFanOutMaxAge), "undated")
	require.Empty(t, TagFanOutValues(post("Note", public, nil, recent), now, tagFanOutMaxAge), "no hashtags")

	// A document from the client stack carries asnormalizer's visibility word instead of `to` and `cc`
	normalized := func(visibility string) streams.Document {
		return streams.NewDocument(map[string]any{
			vocab.PropertyID:        "https://remote.example.com/notes/2",
			vocab.PropertyType:      "Note",
			"visibility":            visibility,
			vocab.PropertyPublished: recent.Format(time.RFC3339),
			vocab.PropertyTag:       []any{map[string]any{vocab.PropertyType: vocab.LinkTypeHashtag, vocab.PropertyName: "#apple"}},
		})
	}

	require.Equal(t, []string{"apple"}, TagFanOutValues(normalized("public"), now, tagFanOutMaxAge))
	require.Empty(t, TagFanOutValues(normalized("unlisted"), now, tagFanOutMaxAge))
	require.Empty(t, TagFanOutValues(normalized("private"), now, tagFanOutMaxAge))
}

// TestMergeTagTimelines keeps the newest public, original posts, each once, and drops the rest
func TestMergeTagTimelines(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	at := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }

	result := mergeTagTimelines([][]tagTimelineStatus{
		{
			{URI: "https://a.example.com/1", Visibility: "public", CreatedAt: at(3 * time.Hour)},
			{URI: "https://a.example.com/2", Visibility: "public", CreatedAt: at(time.Hour)},
			{URI: "https://a.example.com/boost", Visibility: "public", CreatedAt: at(time.Hour), Reblog: []byte(`{"uri":"x"}`)},
			{URI: "https://a.example.com/unlisted", Visibility: "unlisted", CreatedAt: at(time.Hour)},
			{URI: "https://a.example.com/old", Visibility: "public", CreatedAt: at(8 * 24 * time.Hour)},
		},
		{
			{URI: "https://a.example.com/1", Visibility: "public", CreatedAt: at(3 * time.Hour)},
			{URI: "https://b.example.com/1", Visibility: "public", CreatedAt: at(2 * time.Hour), Reblog: []byte(`null`)},
			{URI: "", Visibility: "public", CreatedAt: at(time.Hour)},
		},
	}, now)

	require.Equal(t, []string{"https://a.example.com/2", "https://b.example.com/1", "https://a.example.com/1"}, result)
}
