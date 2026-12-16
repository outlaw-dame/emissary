package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestNewsFeedSegments_SplitEveryItemOnce files a NewsItem of every shape and checks that the Subscriptions
// and For You criteria between them cover each one, and that only muted and disliked items fall outside both.
func TestNewsFeedSegments_SplitEveryItemOnce(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	ctx := t.Context()

	userID := primitive.NewObjectID()
	publication := primitive.NewObjectID()
	person := primitive.NewObjectID()

	// Each case is one document.  The collectionIds field is present, null, empty, missing, or filled.
	cases := []struct {
		name       string
		document   bson.M
		subscribed bool
		forYou     bool
	}{
		{name: "person post, no field", document: bson.M{"origin": bson.M{"followingId": person, "type": "PRIMARY"}}, forYou: true},
		{name: "person post, null", document: bson.M{"collectionIds": nil, "origin": bson.M{"followingId": person, "type": "PRIMARY"}}, forYou: true},
		{name: "person post, empty array", document: bson.M{"collectionIds": bson.A{}, "origin": bson.M{"followingId": person, "type": "PRIMARY"}}, forYou: true},
		{name: "tag only, no origin", document: bson.M{"matchedTags": bson.A{"go"}}, forYou: true},
		{name: "publication post by list", document: bson.M{"primaryFollowingIds": bson.A{publication}}, subscribed: true},
		{name: "publication post by origin", document: bson.M{"origin": bson.M{"followingId": publication, "type": "PRIMARY"}}, subscribed: true},
		{name: "publication boosted by a person", document: bson.M{"origin": bson.M{"followingId": publication, "type": "ANNOUNCE"}}, forYou: true},
		{name: "collection post", document: bson.M{"collectionIds": bson.A{"abc"}, "origin": bson.M{"type": "COLLECTION"}}, subscribed: true},
		{name: "collection origin, empty ids", document: bson.M{"collectionIds": bson.A{}, "origin": bson.M{"type": "COLLECTION"}}},
		{name: "collection origin, no ids", document: bson.M{"origin": bson.M{"type": "COLLECTION"}}},
		{name: "collection and tag", document: bson.M{"collectionIds": bson.A{"abc"}, "matchedTags": bson.A{"go"}}, subscribed: true},
		{name: "collection post by a publication", document: bson.M{"collectionIds": bson.A{"abc"}, "primaryFollowingIds": bson.A{publication}}, subscribed: true},
		{name: "muted person post", document: bson.M{"stateId": model.NewsItemStateMuted, "origin": bson.M{"followingId": person, "type": "PRIMARY"}}},
		{name: "disliked", document: bson.M{"origin": bson.M{"followingId": person, "type": "DISLIKE"}}},
		{name: "muted publication post", document: bson.M{"stateId": model.NewsItemStateMuted, "primaryFollowingIds": bson.A{publication}}, subscribed: true},
	}

	ids := make(map[primitive.ObjectID]int, len(cases))

	for index, testCase := range cases {
		testCase.document["_id"] = primitive.NewObjectID()
		testCase.document["userId"] = userID
		testCase.document["rank"] = int64(index + 1)
		testCase.document["deleteDate"] = int64(0)

		if _, ok := testCase.document["stateId"]; !ok {
			testCase.document["stateId"] = model.NewsItemStateUnread
		}

		_, err := database.Collection("NewsFeed").InsertOne(ctx, testCase.document)
		require.NoError(t, err, testCase.name)
		ids[testCase.document["_id"].(primitive.ObjectID)] = index
	}

	// Someone else's item that would match, to prove the criteria are not the only scope
	_, err := database.Collection("NewsFeed").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "userId": primitive.NewObjectID(), "rank": int64(99), "deleteDate": int64(0), "stateId": "UNREAD"})
	require.NoError(t, err)

	feed := NewNewsFeed()
	publications := []primitive.ObjectID{publication}

	matches := func(criteria exp.Expression) map[int]bool {
		items, err := feed.QueryByUserID(session, userID, criteria)
		require.NoError(t, err)

		result := make(map[int]bool, len(items))
		for _, item := range items {
			result[ids[item.NewsItemID]] = true
		}
		return result
	}

	subscriptions := matches(SubscriptionsAPICriteria(publications))
	forYou := matches(ForYouCriteria(publications))

	for index, testCase := range cases {
		require.Equal(t, testCase.subscribed, subscriptions[index], "Subscriptions: "+testCase.name)
		require.Equal(t, testCase.forYou, forYou[index], "For You: "+testCase.name)
		require.False(t, subscriptions[index] && forYou[index], "in both: "+testCase.name)
	}

	// A User with no publications at all sends a nil list, which MongoDB would refuse in $in
	require.NotPanics(t, func() {
		_ = matches(ForYouCriteria(nil))
		_ = matches(SubscriptionsAPICriteria(nil))
		_ = matches(PublicationPostCriteria(nil))
		_ = matches(NotPublicationPostCriteria(nil))
	})
}

// A page of any feed segment is read in rank order from idx_NewsFeed_User_Rank: MongoDB stops after the rows the
// page needs, and does not examine the User's whole feed to sort it.  The filters are the ones the handlers send,
// built the way NewsFeed.Query builds them.
func TestNewsFeedSegments_PageIsServedByTheRankIndex(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := t.Context()

	require.NoError(t, indexsync.NewsFeed(ctx, database))

	userID := primitive.NewObjectID()
	publication := primitive.NewObjectID()
	publications := []primitive.ObjectID{publication}

	const rows = 3000

	documents := make([]any, 0, rows*2)

	for index := range rows {
		for _, owner := range []primitive.ObjectID{userID, primitive.NewObjectID()} {
			documents = append(documents, bson.M{
				"_id":        primitive.NewObjectID(),
				"userId":     owner,
				"rank":       int64(index + 1),
				"deleteDate": int64(0),
				"stateId":    model.NewsItemStateUnread,
				"origin":     bson.M{"followingId": primitive.NewObjectID(), "type": "PRIMARY"},
			})
		}
	}

	_, err := database.Collection("NewsFeed").InsertMany(ctx, documents)
	require.NoError(t, err)

	filters := map[string]exp.Expression{
		"home":          exp.All(),
		"for you":       ForYouCriteria(publications),
		"subscriptions": SubscriptionsAPICriteria(publications),
	}

	for name, segment := range filters {
		t.Run(name, func(t *testing.T) {

			criteria := exp.And(exp.LessThan("rank", int64(rows-100)), segment).AndEqual("userId", userID)
			filter := mongodb.ExpressionToBSON(notDeleted(criteria))

			var explained bson.M
			require.NoError(t, database.RunCommand(ctx, bson.D{
				{Key: "explain", Value: bson.D{
					{Key: "find", Value: "NewsFeed"},
					{Key: "filter", Value: filter},
					{Key: "sort", Value: bson.D{{Key: "rank", Value: -1}}},
					{Key: "limit", Value: 21},
				}},
				{Key: "verbosity", Value: "executionStats"},
			}).Decode(&explained))

			// Only the winning plan counts: the plans MongoDB tried and dropped sort in memory
			planner, ok := explained["queryPlanner"].(bson.M)
			require.True(t, ok)
			plan, err := json.Marshal(planner["winningPlan"])
			require.NoError(t, err)
			require.True(t, strings.Contains(string(plan), `"indexName":"idx_NewsFeed_User_Rank"`), "winning plan: %s", plan)
			require.False(t, strings.Contains(string(plan), `"SORT"`), "the index supplies the order, winning plan: %s", plan)

			stats, ok := explained["executionStats"].(bson.M)
			require.True(t, ok)

			// Segments that match nothing here (Subscriptions has no publication rows) walk further, but never the whole feed
			require.Less(t, toInt(stats["totalDocsExamined"]), int64(rows), name)

			if name != "subscriptions" {
				require.EqualValues(t, 21, toInt(stats["nReturned"]))
				require.LessOrEqual(t, toInt(stats["totalDocsExamined"]), int64(21), name)
			}
		})
	}
}

// toInt reads a count from an explain document, which the driver decodes as int32 or int64
func toInt(value any) int64 {
	switch typed := value.(type) {
	case int32:
		return int64(typed)
	case int64:
		return typed
	}
	return -1
}
