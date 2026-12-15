package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// TestRecommendation_LocalMemberThatIsNotIndexable follows one local member through the ways a list is read while
// they turn search indexing off and back on.  Such a member stays listed for everyone (that is the behavior from
// before indexing was considered), but the saved Collection reader skips them, and only the list's owner is told
// so.  No other viewer receives the flag, and an indexable member is never flagged.
func TestRecommendation_LocalMemberThatIsNotIndexable(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))

	userService := &User{}
	recommendation := &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: "https://local.example"}

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const (
		steady = "https://local.example/@steady"
		quiet  = "https://local.example/@quiet"
	)

	paper := fixture.owner("paper", nil)
	fixture.owner("steady", bson.M{"isIndexable": true})
	fixture.owner("quiet", bson.M{"isIndexable": false})

	fixture.member(paper, steady, model.FeatureStateAuthorized, bson.M{"rank": 1})
	fixture.member(paper, quiet, model.FeatureStateAuthorized, bson.M{"rank": 2})

	setIndexable := func(value bool) {
		_, err := database.Collection("User").UpdateOne(context.Background(), bson.M{"username": "quiet"}, bson.M{"$set": bson.M{"isIndexable": value}})
		require.NoError(t, err)
	}

	actors := func(items []model.RecommendationItem) []string {
		result := make([]string, 0, len(items))
		for _, item := range items {
			result = append(result, item.ActorID)
		}
		return result
	}

	// Not indexable: both rows stay listed for the owner and for everyone else
	ownerView, err := recommendation.QueryVisible(session, paper, true)
	require.NoError(t, err)
	require.Equal(t, []string{steady, quiet}, actors(ownerView))

	othersView, err := recommendation.QueryVisible(session, paper, false)
	require.NoError(t, err)
	require.Equal(t, []string{steady, quiet}, actors(othersView), "the member is not dropped from anyone's list")

	// The owner is told about the member who is not read, and about nobody else
	require.False(t, ownerView[0].IsNotRead)
	require.Equal(t, "", ownerView[0].NotReadReason())
	require.True(t, ownerView[1].IsNotRead)
	require.False(t, ownerView[1].IsHidden(), "a row that is not read is still shown")
	require.Contains(t, ownerView[1].NotReadReason(), "not included in search engines")
	require.Contains(t, ownerView[1].NotReadReason(), "not read into saved Collections")

	// No other viewer is told anything about the member's setting
	for _, item := range othersView {
		require.False(t, item.IsNotRead)
		require.Equal(t, "", item.NotReadReason())
	}

	// Turned on: the notice goes at once, and the row never moved
	setIndexable(true)
	ownerView, err = recommendation.QueryVisible(session, paper, true)
	require.NoError(t, err)
	require.Equal(t, []string{steady, quiet}, actors(ownerView))
	require.False(t, ownerView[1].IsNotRead)

	// Turned off again: it returns
	setIndexable(false)
	ownerView, err = recommendation.QueryVisible(session, paper, true)
	require.NoError(t, err)
	require.True(t, ownerView[1].IsNotRead)
}
