package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const collectionTestAuthor = "https://remote.example.com/@author"

// collectionItem returns a NewsItem that only a saved Collection brought
func collectionItem(author string, collectionIDs ...string) model.NewsItem {
	result := model.NewNewsItem()
	result.URL = "https://remote.example.com/notes/1"
	result.AddReference(model.OriginLink{Type: model.OriginTypeCollection, URL: author})
	result.AddCollectionIDs(collectionIDs...)
	return result
}

// followedItem returns a NewsItem that a Following delivered as the author's own post
func followedItem(followingID primitive.ObjectID) model.NewsItem {
	result := model.NewNewsItem()
	result.URL = "https://remote.example.com/notes/1"
	result.FollowingID = followingID
	result.AddReference(model.OriginLink{Type: model.OriginTypePrimary, FollowingID: followingID, URL: collectionTestAuthor})
	return result
}

// TestMergeNewsItem_FollowedSourceAdoptsCollectionItem makes the first Following to deliver a Collection's item
// its origin, and drops the Collection ids, because the item is no longer there on a Collection's account
func TestMergeNewsItem_FollowedSourceAdoptsCollectionItem(t *testing.T) {

	previous := collectionItem(collectionTestAuthor, "aaa", "bbb")
	followingID := primitive.NewObjectID()

	require.Equal(t, newsItemOriginAdded, mergeNewsItem(&previous, followedItem(followingID)))
	require.False(t, previous.IsFromCollection())
	require.Equal(t, model.OriginTypePrimary, previous.Origin.Type)
	require.Equal(t, followingID, previous.FollowingID)
	require.Empty(t, previous.CollectionIDs)
}

// TestMergeNewsItem_CollectionNeverTakesAFollowedItem leaves a followed item exactly as it was, and does not
// record the Collection on it
func TestMergeNewsItem_CollectionNeverTakesAFollowedItem(t *testing.T) {

	followingID := primitive.NewObjectID()
	previous := followedItem(followingID)
	previous.MarkRead()

	require.Equal(t, newsItemUnchanged, mergeNewsItem(&previous, collectionItem(collectionTestAuthor, "aaa")))
	require.Equal(t, model.OriginTypePrimary, previous.Origin.Type)
	require.Equal(t, followingID, previous.FollowingID)
	require.Empty(t, previous.CollectionIDs)
	require.Len(t, previous.References, 1, "a Collection is never a reference")
	require.Equal(t, model.NewsItemStateRead, previous.StateID, "a Collection never marks an item unread again")
}

// TestMergeNewsItem_TwoCollectionsShareOneItem adds the second Collection's id, once, and nothing else
func TestMergeNewsItem_TwoCollectionsShareOneItem(t *testing.T) {

	previous := collectionItem(collectionTestAuthor, "aaa")

	require.Equal(t, newsItemCollectionsAdded, mergeNewsItem(&previous, collectionItem(collectionTestAuthor, "bbb")))
	require.Equal(t, newsItemUnchanged, mergeNewsItem(&previous, collectionItem(collectionTestAuthor, "bbb")), "a repeat delivery changes nothing")
	require.Equal(t, newsItemUnchanged, mergeNewsItem(&previous, collectionItem(collectionTestAuthor, "aaa", "bbb")))

	require.Equal(t, []string{"aaa", "bbb"}, []string(previous.CollectionIDs))
	require.Equal(t, model.OriginTypeCollection, previous.Origin.Type)
	require.Len(t, previous.References, 1)
}

// TestMergeNewsItem_TagAndCollectionKeepTheFirstOrigin lets a tag and a Collection each add their own name to an
// item the other brought, without either changing the origin
func TestMergeNewsItem_TagAndCollectionKeepTheFirstOrigin(t *testing.T) {

	previous := collectionItem(collectionTestAuthor, "aaa")
	require.Equal(t, newsItemTagsAdded, mergeNewsItem(&previous, tagItem(collectionTestAuthor, "apple")))
	require.Equal(t, model.OriginTypeCollection, previous.Origin.Type)
	require.Equal(t, []string{"apple"}, []string(previous.MatchedTags))
	require.Equal(t, []string{"aaa"}, []string(previous.CollectionIDs))

	previous = tagItem(collectionTestAuthor, "apple")
	require.Equal(t, newsItemCollectionsAdded, mergeNewsItem(&previous, collectionItem(collectionTestAuthor, "aaa")))
	require.Equal(t, model.OriginTypeTag, previous.Origin.Type)
	require.Equal(t, []string{"aaa"}, []string(previous.CollectionIDs))

	// A Following that arrives later takes both over, and only the tag's name is kept, as before
	followingID := primitive.NewObjectID()
	require.Equal(t, newsItemOriginAdded, mergeNewsItem(&previous, followedItem(followingID)))
	require.Equal(t, followingID, previous.FollowingID)
	require.Empty(t, previous.CollectionIDs)
	require.Equal(t, []string{"apple"}, []string(previous.MatchedTags))
}

// TestSaveViaNewsItem_NothingToRecordIsNothingToSave pins that an empty reason never reaches the database
func TestSaveViaNewsItem_NothingToRecordIsNothingToSave(t *testing.T) {

	require.True(t, newsItemVia{originType: model.OriginTypeTag}.isEmpty())
	require.True(t, newsItemVia{originType: model.OriginTypeCollection, tags: []string{"apple"}}.isEmpty(), "a tag is no reason for a Collection's item")
	require.True(t, newsItemVia{originType: model.OriginTypeTag, collectionIDs: []string{"aaa"}}.isEmpty())
	require.True(t, newsItemVia{originType: "PRIMARY", tags: []string{"apple"}}.isEmpty(), "only a tag or a Collection is a reason here")
	require.False(t, newsItemVia{originType: model.OriginTypeTag, tags: []string{"apple"}}.isEmpty())
	require.False(t, newsItemVia{originType: model.OriginTypeCollection, collectionIDs: []string{"aaa"}}.isEmpty())
}
