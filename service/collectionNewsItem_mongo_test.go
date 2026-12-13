package service

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against the local replica set and skip without it.

// TestSaveCollectionNewsItem_OriginAndMerge walks one post through a Collection, a second Collection, a repeat
// delivery, and a Following, and checks the stored NewsItem after each
func TestSaveCollectionNewsItem_OriginAndMerge(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()
	post := harness.publicPost("https://remote.example.com/notes/1")

	saved, err := harness.following.SaveCollectionNewsItem(session, userID, post, []string{"aaa"})
	require.NoError(t, err)
	require.True(t, saved)

	items := harness.newsItems(t, userID)
	require.Len(t, items, 1)
	require.Equal(t, model.OriginTypeCollection, items[0].Origin.Type)
	require.Equal(t, "https://remote.example.com/@author", items[0].Origin.URL, "the post shows as its author's")
	require.Equal(t, "Author", items[0].Origin.Label)
	require.True(t, items[0].FollowingID.IsZero())
	require.Equal(t, []string{"aaa"}, []string(items[0].CollectionIDs))
	require.Empty(t, items[0].MatchedTags)

	// The same delivery again changes nothing
	saved, err = harness.following.SaveCollectionNewsItem(session, userID, post, []string{"aaa"})
	require.NoError(t, err)
	require.False(t, saved)

	// A second Collection adds its id to the one item
	saved, err = harness.following.SaveCollectionNewsItem(session, userID, post, []string{"bbb"})
	require.NoError(t, err)
	require.True(t, saved)

	items = harness.newsItems(t, userID)
	require.Len(t, items, 1)
	require.Equal(t, []string{"aaa", "bbb"}, []string(items[0].CollectionIDs))

	// A Following delivers the same post: still one item, now the Following's, with the Collection ids gone
	following := model.NewFollowing()
	following.UserID = userID
	following.URL = "https://remote.example.com/@author"
	following.Label = "Author"
	arriving := getNewsItem(userID, post)
	arriving.FollowingID = following.FollowingID
	arriving.AddReference(following.Origin(model.OriginTypePrimary))

	result, _, err := harness.following.saveUniqueNewsItem(session, arriving)
	require.NoError(t, err)
	require.Equal(t, newsItemOriginAdded, result)

	items = harness.newsItems(t, userID)
	require.Len(t, items, 1, "a user who follows the author has exactly one item for the post")
	require.Equal(t, model.OriginTypePrimary, items[0].Origin.Type)
	require.Equal(t, following.FollowingID, items[0].FollowingID)
	require.Empty(t, items[0].CollectionIDs)

	// And a Collection that delivers it afterwards leaves it alone
	saved, err = harness.following.SaveCollectionNewsItem(session, userID, post, []string{"aaa"})
	require.NoError(t, err)
	require.False(t, saved)

	items = harness.newsItems(t, userID)
	require.Len(t, items, 1)
	require.Empty(t, items[0].CollectionIDs)
	require.Equal(t, following.FollowingID, items[0].FollowingID)
}

// TestSaveCollectionNewsItem_FollowingFirst gives a followed author's post no Collection at all
func TestSaveCollectionNewsItem_FollowingFirst(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()
	post := harness.publicPost("https://remote.example.com/notes/1")

	following := model.NewFollowing()
	following.UserID = userID
	following.URL = "https://remote.example.com/@author"
	following.Label = "Author"
	arriving := getNewsItem(userID, post)
	arriving.FollowingID = following.FollowingID
	arriving.AddReference(following.Origin(model.OriginTypePrimary))

	_, _, err := harness.following.saveUniqueNewsItem(session, arriving)
	require.NoError(t, err)

	saved, err := harness.following.SaveCollectionNewsItem(session, userID, post, []string{"aaa"})
	require.NoError(t, err)
	require.False(t, saved)

	items := harness.newsItems(t, userID)
	require.Len(t, items, 1)
	require.Equal(t, model.OriginTypePrimary, items[0].Origin.Type)
	require.Empty(t, items[0].CollectionIDs)
}

// TestSaveCollectionNewsItem_AppliesTheUsersRules drops what the User's own rules filter, skips the User's own
// posts, and ignores a call with nothing to record
func TestSaveCollectionNewsItem_AppliesTheUsersRules(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)

	plain := primitive.NewObjectID()
	blocksDomain := primitive.NewObjectID()
	mutesTag := primitive.NewObjectID()
	blocksAuthor := primitive.NewObjectID()

	saveRule := func(userID primitive.ObjectID, ruleType string, action string, trigger string) {
		rule := model.NewRule()
		rule.UserID = userID
		rule.Type = ruleType
		rule.Action = action
		rule.Trigger = trigger
		rule.MatchKey = model.RuleMatchKey(ruleType, trigger)
		require.NoError(t, session.Collection("Rule").Save(&rule, "test setup"))
	}

	saveRule(blocksDomain, model.RuleTypeDomain, model.RuleActionBlock, "remote.example.com")
	saveRule(mutesTag, model.RuleTypeTag, model.RuleActionMute, "politics")
	saveRule(blocksAuthor, model.RuleTypeActor, model.RuleActionBlock, "https://remote.example.com/@author")

	post := harness.publicPost("https://remote.example.com/notes/2", "politics")

	for _, userID := range []primitive.ObjectID{plain, blocksDomain, mutesTag, blocksAuthor} {
		_, err := harness.following.SaveCollectionNewsItem(session, userID, post, []string{"aaa"})
		require.NoError(t, err)
	}

	require.Len(t, harness.newsItems(t, plain), 1)
	require.Empty(t, harness.newsItems(t, blocksDomain))
	require.Empty(t, harness.newsItems(t, mutesTag))
	require.Empty(t, harness.newsItems(t, blocksAuthor))

	// A User's own post never comes back through a Collection they saved
	own := harness.tagPost("https://local.example.com/notes/3", tagTestHost+"/@"+plain.Hex(), time.Now(), []string{"https://www.w3.org/ns/activitystreams#Public"}, nil)
	saved, err := harness.following.SaveCollectionNewsItem(session, plain, own, []string{"aaa"})
	require.NoError(t, err)
	require.False(t, saved)
	require.Len(t, harness.newsItems(t, plain), 1, "only the remote post")

	// No ids, no User, or no post: nothing is saved
	for _, check := range []struct {
		userID primitive.ObjectID
		doc    streams.Document
		ids    []string
	}{
		{plain, post, nil},
		{primitive.NilObjectID, post, []string{"aaa"}},
		{plain, streams.NilDocument(), []string{"aaa"}},
	} {
		saved, err := harness.following.SaveCollectionNewsItem(session, check.userID, check.doc, check.ids)
		require.NoError(t, err)
		require.False(t, saved)
	}
}

// TestTagFollow_UnfollowKeepsWhatACollectionBrought unfollows a tag and keeps an item a saved Collection also
// brought, while still removing the item only the tag brought
func TestTagFollow_UnfollowKeepsWhatACollectionBrought(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	_, err := harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)

	tagOnly := harness.publicPost("https://remote.example.com/notes/tag-only", "apple")
	tagFirst := harness.publicPost("https://remote.example.com/notes/tag-first", "apple")
	collectionFirst := harness.publicPost("https://remote.example.com/notes/collection-first", "apple")

	_, err = harness.tagFollow.FanOut(session, tagOnly, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)

	// The tag arrives first, then a Collection
	_, err = harness.tagFollow.FanOut(session, tagFirst, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)
	_, err = harness.following.SaveCollectionNewsItem(session, userID, tagFirst, []string{"aaa"})
	require.NoError(t, err)

	// A Collection arrives first, then the tag
	_, err = harness.following.SaveCollectionNewsItem(session, userID, collectionFirst, []string{"aaa"})
	require.NoError(t, err)
	_, err = harness.tagFollow.FanOut(session, collectionFirst, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)

	_, err = harness.tagFollow.Unfollow(session, userID, "apple")
	require.NoError(t, err)

	remaining := make(map[string]model.NewsItem)
	for _, item := range harness.newsItems(t, userID) {
		remaining[item.URL] = item
	}

	require.NotContains(t, remaining, "https://remote.example.com/notes/tag-only")
	require.Contains(t, remaining, "https://remote.example.com/notes/tag-first")
	require.Contains(t, remaining, "https://remote.example.com/notes/collection-first")
	require.Empty(t, remaining["https://remote.example.com/notes/tag-first"].MatchedTags)
	require.Equal(t, []string{"aaa"}, []string(remaining["https://remote.example.com/notes/collection-first"].CollectionIDs))
	require.Empty(t, remaining["https://remote.example.com/notes/collection-first"].MatchedTags)
}
