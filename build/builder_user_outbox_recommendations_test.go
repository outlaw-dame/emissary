package build

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestRecommendedActorDocument builds the actor a template reads from stored data alone, so drawing a list
// never fetches anything
func TestRecommendedActorDocument(t *testing.T) {

	item := model.RecommendationItem{
		Recommendation: model.Recommendation{ActorID: "https://remote.example/users/writer"},
		ActorName:      "Writer",
		ActorIconURL:   "https://remote.example/w.png",
	}

	actor := recommendedActorDocument(item)
	require.Equal(t, "https://remote.example/users/writer", actor.ID())
	require.Equal(t, "Writer", actor.Name())
	require.False(t, actor.Icon().IsNil())
	require.Equal(t, "https://remote.example/w.png", actor.Icon().Href())

	// Nothing stored: an empty name and no icon, which templates draw as the address and a blank avatar
	empty := recommendedActorDocument(model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "https://remote.example/users/quiet"}})
	require.Equal(t, "", empty.Name())
	require.True(t, empty.Icon().IsNil())
}

// TestRecommendingOwnerLink never hands a template the publication's email address
func TestRecommendingOwnerLink(t *testing.T) {

	owner := model.NewUser()
	owner.UserID = primitive.NewObjectID()
	owner.DisplayName = "The Paper"
	owner.ProfileURL = "https://local.example/@paper"
	owner.EmailAddress = "editor@paper.example"

	link := recommendingOwnerLink(&owner)
	require.Empty(t, link.EmailAddress)
	require.Equal(t, "The Paper", link.Name)
	require.Equal(t, "https://local.example/@paper", link.ProfileURL)
}

// TestOutbox_RecommendationMemo shares one read between copies of the builder, and forgets it after a change
func TestOutbox_RecommendationMemo(t *testing.T) {

	items := []model.RecommendationItem{{Recommendation: model.Recommendation{ActorID: "https://a.example/a"}}}

	outbox := Outbox{_user: &model.User{}, _recommendations: &recommendationMemo{loaded: true, items: items}}
	copied := outbox

	result, err := copied.recommendationItems()
	require.NoError(t, err)
	require.Equal(t, items, result, "a copy reads the same memo without querying")

	count, err := outbox.RecommendationCount()
	require.NoError(t, err)
	require.Equal(t, 1, count)

	var changer recommendationListChanger = copied
	changer.forgetRecommendations()
	require.False(t, outbox._recommendations.loaded, "forgetting through one copy forgets for all")
}
