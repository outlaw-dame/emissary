package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// starterPackTestOwner returns a publication that may keep a starter pack
func starterPackTestOwner() model.User {
	owner := model.NewUser()
	owner.AccountType = model.AccountTypeWriter
	owner.IsPublic = true
	owner.IsDiscoverable = true
	return owner
}

// TestIsStarterPackOwner offers only a public, discoverable publication's list that has not moved, never the
// viewer's own
func TestIsStarterPackOwner(t *testing.T) {

	viewerID := primitive.NewObjectID()

	owner := starterPackTestOwner()
	require.True(t, isStarterPackOwner(owner, viewerID))

	require.False(t, isStarterPackOwner(owner, owner.UserID), "never the viewer's own list")

	standard := starterPackTestOwner()
	standard.AccountType = model.AccountTypeStandard
	require.False(t, isStarterPackOwner(standard, viewerID), "only a publication keeps a list")

	private := starterPackTestOwner()
	private.IsPublic = false
	require.False(t, isStarterPackOwner(private, viewerID))

	shy := starterPackTestOwner()
	shy.IsDiscoverable = false
	require.False(t, isStarterPackOwner(shy, viewerID), "a pack is a recommendation, which discoverable consents to")

	moved := starterPackTestOwner()
	moved.MovedTo = "https://elsewhere.example/users/paper"
	require.False(t, isStarterPackOwner(moved, viewerID))
}

// TestStarterPack_TopicsMatchFollowedTags matches a list's topics against the User's followed hashtags with
// NormalizeHashtag on both sides, names the matches in the User's spelling and follow order, and lets the
// list's own topic replace the publication's featured hashtags
func TestStarterPack_TopicsMatchFollowedTags(t *testing.T) {

	interests := newSuggestionInterests([]model.TagFollow{
		{Name: "Écriture", Value: "ecriture"}, // newest
		{Name: "Poetry", Value: "poetry"},
		{Name: "Science", Value: "science"},
	})

	owner := starterPackTestOwner()
	owner.Hashtags = []string{"POETRY", "#ecriture", "cooking"}

	require.Equal(t, []string{"Écriture", "Poetry"}, interests.match(owner.StarterPackTopics()), "case, accents, and # never decide")

	owner.RecommendsTopic = "#Science"
	require.Equal(t, []string{"Science"}, owner.StarterPackTopics(), "the list's own topic replaces the featured hashtags")
	require.Equal(t, []string{"Science"}, interests.match(owner.StarterPackTopics()))

	owner.RecommendsTopic = "!!!"
	require.Equal(t, []string{"Écriture", "Poetry"}, interests.match(owner.StarterPackTopics()), "a topic that is not a hashtag is ignored")
}

// TestRankStarterPacks ranks by matched hashtags, then members, then name, then ID, and keeps at most maxPacks
func TestRankStarterPacks(t *testing.T) {

	pack := func(name string, matched int, members int) model.StarterPack {
		owner := starterPackTestOwner()
		owner.RecommendsName = name
		result := model.StarterPack{Owner: owner}
		for range matched {
			result.MatchedTags = append(result.MatchedTags, "tag")
		}
		for range members {
			result.Members = append(result.Members, model.SuggestionCandidate{})
		}
		return result
	}

	packs := []model.StarterPack{
		pack("bravo", 1, 9),
		pack("alpha", 1, 9),
		pack("many", 1, 30),
		pack("two tags", 2, 1),
	}

	ranked := rankStarterPacks(packs, 3)

	names := make([]string, 0, len(ranked))
	for _, item := range ranked {
		names = append(names, item.Name())
	}

	require.Equal(t, []string{"two tags", "many", "alpha"}, names)
}

// TestSortRecommendationItems puts a list's rows in the owner's order: rank, then ID
func TestSortRecommendationItems(t *testing.T) {

	first := primitive.NewObjectID()
	second := primitive.NewObjectID()

	items := []model.RecommendationItem{
		{Recommendation: model.Recommendation{RecommendationID: second, Rank: 2}},
		{Recommendation: model.Recommendation{RecommendationID: second, Rank: 1, ActorID: "b"}},
		{Recommendation: model.Recommendation{RecommendationID: first, Rank: 1, ActorID: "a"}},
	}

	sortRecommendationItems(items)

	require.Equal(t, "a", items[0].ActorID)
	require.Equal(t, "b", items[1].ActorID)
	require.Equal(t, 2, items[2].Rank)
}
