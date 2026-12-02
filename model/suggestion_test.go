package model

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestSuggestionSources keeps only Mastodon's five values, each once, in a fixed order, and never returns nil
func TestSuggestionSources(t *testing.T) {

	require.Equal(t, []string{}, SuggestionSources(nil), "no reason is an empty list, never null")

	require.Equal(t,
		[]string{SuggestionSourceFeatured, SuggestionSourceMostFollowed, SuggestionSourceFriendsOfFriends},
		SuggestionSources([]string{"friends_of_friends", "recommended_by", "most_followed", "featured", "featured", "staff", ""}),
	)

	for _, value := range []string{"featured", "most_followed", "most_interactions", "similar_to_recently_followed", "friends_of_friends"} {
		require.True(t, IsSuggestionSource(value), value)
	}

	for _, value := range []string{"", "staff", "global", "past_interactions", "recommended_by", "Featured"} {
		require.False(t, IsSuggestionSource(value), value)
	}
}

// TestSuggestionLegacySource maps the first source as Mastodon's serializer does, with global for none
func TestSuggestionLegacySource(t *testing.T) {

	cases := map[string][]string{
		SuggestionLegacySourceStaff:            {SuggestionSourceFeatured, SuggestionSourceFriendsOfFriends},
		SuggestionLegacySourceGlobal:           {SuggestionSourceMostFollowed, SuggestionSourceFriendsOfFriends},
		SuggestionLegacySourcePastInteractions: {SuggestionSourceFriendsOfFriends},
	}

	for expected, sources := range cases {
		require.Equal(t, expected, SuggestionLegacySource(SuggestionSources(sources)), sources)
	}

	require.Equal(t, SuggestionLegacySourceGlobal, SuggestionLegacySource([]string{SuggestionSourceMostInteractions}))
	require.Equal(t, SuggestionLegacySourcePastInteractions, SuggestionLegacySource([]string{SuggestionSourceSimilarToRecentlyFollowed}))
	require.Equal(t, SuggestionLegacySourceGlobal, SuggestionLegacySource(nil), "an account with no standard source falls back to global")
	require.Equal(t, SuggestionLegacySourceGlobal, SuggestionLegacySource([]string{}))
}

// TestSuggestionCandidate_AddSource ignores anything Mastodon has no name for, and adds each value once
func TestSuggestionCandidate_AddSource(t *testing.T) {

	candidate := SuggestionCandidate{}
	candidate.AddSource(SuggestionSourceFeatured)
	candidate.AddSource("recommended_by")
	candidate.AddSource(SuggestionSourceFeatured)
	candidate.AddSource("")

	require.Equal(t, []string{SuggestionSourceFeatured}, candidate.Sources)

	publication := primitive.NewObjectID()
	candidate.AddRecommendedBy(publication)
	candidate.AddRecommendedBy(publication)
	candidate.AddRecommendedBy(primitive.NilObjectID)
	require.Equal(t, []primitive.ObjectID{publication}, candidate.RecommendedBy)
}

// TestCompareSuggestionCandidates orders staff picks, then publications, then friends, then popularity, then
// the order found, and is stable
func TestCompareSuggestionCandidates(t *testing.T) {

	one, two, three := primitive.NewObjectID(), primitive.NewObjectID(), primitive.NewObjectID()

	candidates := []SuggestionCandidate{
		{ActorID: "popular-unranked", Sources: []string{SuggestionSourceMostFollowed}, Order: 0},
		{ActorID: "popular-2", Sources: []string{SuggestionSourceMostFollowed}, PopularRank: 2, Order: 1},
		{ActorID: "popular-1", Sources: []string{SuggestionSourceMostFollowed}, PopularRank: 1, Order: 2},
		{ActorID: "friends-2", Sources: []string{SuggestionSourceFriendsOfFriends}, FriendCount: 2, Order: 3},
		{ActorID: "friends-5", Sources: []string{SuggestionSourceFriendsOfFriends}, FriendCount: 5, Order: 4},
		{ActorID: "recommended-1", RecommendedBy: []primitive.ObjectID{one}, Sources: []string{}, Order: 5},
		{ActorID: "recommended-3", RecommendedBy: []primitive.ObjectID{one, two, three}, Sources: []string{}, Order: 6},
		{ActorID: "featured-late", Sources: []string{SuggestionSourceFeatured}, Order: 8},
		{ActorID: "featured-early", Sources: []string{SuggestionSourceFeatured}, Order: 7},
		{ActorID: "nothing-special-a", Sources: []string{}, Order: 9},
		{ActorID: "nothing-special-b", Sources: []string{}, Order: 10},
	}

	slices.SortStableFunc(candidates, CompareSuggestionCandidates)

	order := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		order = append(order, candidate.ActorID)
	}

	require.Equal(t, []string{
		"featured-early", "featured-late",
		"recommended-3", "recommended-1",
		"friends-5", "friends-2",
		"popular-1", "popular-2", "popular-unranked",
		"nothing-special-a", "nothing-special-b",
	}, order)
}

// TestSuggestionReason names the recommending publications in plain text
func TestSuggestionReason(t *testing.T) {
	require.Equal(t, "", SuggestionReason(nil, 0))
	require.Equal(t, "Recommended by The Slow Hour", SuggestionReason([]string{"The Slow Hour"}, 1))
	require.Equal(t, "Recommended by The Slow Hour and Field Notes", SuggestionReason([]string{"The Slow Hour", "Field Notes"}, 2))
	require.Equal(t, "Recommended by A, B, and C", SuggestionReason([]string{"A", "B", "C"}, 3))
	require.Equal(t, "Recommended by A, B, and 1 other", SuggestionReason([]string{"A", "B"}, 3))
	require.Equal(t, "Recommended by A, B, C, D, E, and 7 others", SuggestionReason([]string{"A", "B", "C", "D", "E"}, 12))
	require.Equal(t, "Recommended by A", SuggestionReason([]string{"A", " "}, 0), "a blank name is skipped, and total never undercounts")
}

// TestSuggestionCandidate_WireSources sends a publication's pick as `featured`, so `sources` is never empty for a
// candidate with a reason, and maps it to `staff` as Mastodon's serializer maps featured
func TestSuggestionCandidate_WireSources(t *testing.T) {

	picked := SuggestionCandidate{ActorID: "a", Sources: []string{}, RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}}
	require.Equal(t, []string{SuggestionSourceFeatured}, picked.WireSources())
	require.Equal(t, SuggestionLegacySourceStaff, SuggestionLegacySource(picked.WireSources()))
	require.Empty(t, picked.Sources, "the candidate itself is unchanged, so it does not sort as a staff pick")

	both := SuggestionCandidate{ActorID: "b", Sources: []string{SuggestionSourceFriendsOfFriends}, RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}}
	require.Equal(t, []string{SuggestionSourceFeatured, SuggestionSourceFriendsOfFriends}, both.WireSources())

	staff := SuggestionCandidate{ActorID: "c", Sources: []string{SuggestionSourceFeatured}, RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}}
	require.Equal(t, []string{SuggestionSourceFeatured}, staff.WireSources(), "featured appears once")

	friend := SuggestionCandidate{ActorID: "d", Sources: []string{SuggestionSourceFriendsOfFriends}}
	require.Equal(t, []string{SuggestionSourceFriendsOfFriends}, friend.WireSources())
}
