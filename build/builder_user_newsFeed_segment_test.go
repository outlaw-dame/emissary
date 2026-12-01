package build

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestNewsfeedSegmentCriteria runs each segment's filter against MongoDB: Subscriptions holds a
// publication's own posts, and For You holds the rest, with nothing in both and nothing in neither
func TestNewsfeedSegmentCriteria(t *testing.T) {

	session := newAttachmentTestSession(t)
	collection := session.Collection("NewsItem")
	userID := primitive.NewObjectID()
	publication := primitive.NewObjectID()
	standard := primitive.NewObjectID()

	insert := func(followingID primitive.ObjectID, originType string) primitive.ObjectID {
		item := model.NewNewsItem()
		item.UserID = userID
		item.Origin.FollowingID = followingID
		item.Origin.Type = originType
		require.NoError(t, collection.Save(&item, "test"))
		return item.NewsItemID
	}

	publicationPost := insert(publication, model.OriginTypePrimary)

	// A friend's boost arrives first, then the publication's own copy: its origin stays the boost
	boostedFirst := model.NewNewsItem()
	boostedFirst.UserID = userID
	boostedFirst.AddReference(model.OriginLink{Type: model.OriginTypeAnnounce, FollowingID: standard, URL: "https://friend.example/@friend"})
	boostedFirst.AddReference(model.OriginLink{Type: model.OriginTypePrimary, FollowingID: publication, URL: "https://writer.example/@writer"})
	require.Equal(t, model.OriginTypeAnnounce, boostedFirst.Origin.Type)
	require.NoError(t, collection.Save(&boostedFirst, "test"))
	publicationBoost := insert(publication, model.OriginTypeAnnounce)
	standardPost := insert(standard, model.OriginTypePrimary)
	tagPost := insert(primitive.NilObjectID, "TAG") // no Following at all, as a followed hashtag's post will be

	ids := func(segment string) map[primitive.ObjectID]bool {
		result := []model.NewsItem{}
		criteria := exp.Equal("userId", userID).And(newsfeedSegmentCriteria(segment, []primitive.ObjectID{publication}))
		require.NoError(t, collection.Query(&result, criteria))
		found := make(map[primitive.ObjectID]bool, len(result))
		for _, item := range result {
			found[item.NewsItemID] = true
		}
		return found
	}

	require.Equal(t, map[primitive.ObjectID]bool{publicationPost: true, boostedFirst.NewsItemID: true}, ids(NewsfeedSegmentSubscriptions))
	require.Equal(t, map[primitive.ObjectID]bool{publicationBoost: true, standardPost: true, tagPost: true}, ids(NewsfeedSegmentForYou))
	require.Len(t, ids(NewsfeedSegmentAll), 5)

	// With no publications at all, Subscriptions is empty and For You holds everything
	none := []model.NewsItem{}
	require.NoError(t, collection.Query(&none, exp.Equal("userId", userID).And(newsfeedSegmentCriteria(NewsfeedSegmentSubscriptions, nil))))
	require.Empty(t, none)
}
