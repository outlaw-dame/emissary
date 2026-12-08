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

// TestSuggestionCandidate_Interests records each interest once, never as a source, and tells an interest-only
// candidate apart
func TestSuggestionCandidate_Interests(t *testing.T) {

	candidate := SuggestionCandidate{}
	require.False(t, candidate.HasReason())

	candidate.AddInterest("Writing")
	candidate.AddInterest("writing")
	candidate.AddInterest(" ")
	candidate.AddInterest("poetry")

	require.Equal(t, []string{"Writing", "poetry"}, candidate.Interests)
	require.Empty(t, candidate.Sources)
	require.True(t, candidate.HasReason())
	require.True(t, candidate.IsInterestOnly())
	require.Equal(t, []string{}, candidate.WireSources(), "an interest is never a Mastodon source")

	candidate.AddSource(SuggestionSourceFriendsOfFriends)
	require.False(t, candidate.IsInterestOnly())

	picked := SuggestionCandidate{Interests: []string{"books"}, RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}}
	require.False(t, picked.IsInterestOnly())
}

// TestCompareSuggestionCandidates_Interests ranks interests after hand-picked accounts, by matched tags, then by
// activity, and leaves the order of candidates without interests as it was
func TestCompareSuggestionCandidates_Interests(t *testing.T) {

	featured := SuggestionCandidate{ActorID: "featured", Sources: []string{SuggestionSourceFeatured}, Order: 9}
	picked := SuggestionCandidate{ActorID: "picked", RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}, Order: 8}
	twoTags := SuggestionCandidate{ActorID: "two", Interests: []string{"a", "b"}, ActiveUntil: 10, Order: 7}
	oneTagActive := SuggestionCandidate{ActorID: "one-active", Interests: []string{"a"}, ActiveUntil: 30, Order: 6}
	oneTagQuiet := SuggestionCandidate{ActorID: "one-quiet", Interests: []string{"b"}, ActiveUntil: 20, Order: 1}
	friend := SuggestionCandidate{ActorID: "friend", Sources: []string{SuggestionSourceFriendsOfFriends}, FriendCount: 5, Order: 2}
	popular := SuggestionCandidate{ActorID: "popular", Sources: []string{SuggestionSourceMostFollowed}, PopularRank: 1, Order: 0}

	list := []SuggestionCandidate{popular, oneTagQuiet, friend, twoTags, picked, oneTagActive, featured}
	slices.SortStableFunc(list, CompareSuggestionCandidates)

	order := make([]string, 0, len(list))
	for _, candidate := range list {
		order = append(order, candidate.ActorID)
	}

	require.Equal(t, []string{"featured", "picked", "two", "one-active", "one-quiet", "friend", "popular"}, order)

	// Without interests, the existing order holds whatever ActiveUntil says
	a := SuggestionCandidate{Sources: []string{SuggestionSourceMostFollowed}, ActiveUntil: 1, Order: 0}
	b := SuggestionCandidate{Sources: []string{SuggestionSourceMostFollowed}, ActiveUntil: 99, Order: 1}
	require.Negative(t, CompareSuggestionCandidates(a, b))
}

// TestSuggestionInterestReason names one, two, or several hashtags, each with one "#"
func TestSuggestionInterestReason(t *testing.T) {
	require.Equal(t, "", SuggestionInterestReason(nil))
	require.Equal(t, "Based on your interest in #Writing", SuggestionInterestReason([]string{"#Writing"}))
	require.Equal(t, "Based on your interests in #writing and #poetry", SuggestionInterestReason([]string{"writing", " ", "poetry"}))
	require.Equal(t, "Based on your interests in #a, #b, and #c", SuggestionInterestReason([]string{"a", "b", "c"}))
}

// TestCompareSuggestionCandidates_Signals orders by collections, then pins, then directories, then an opt-in,
// all after interests and languages and all below a staff pick, a publication's pick, and matched interests
func TestCompareSuggestionCandidates_Signals(t *testing.T) {

	featured := SuggestionCandidate{ActorID: "featured", Sources: []string{SuggestionSourceFeatured}, Order: 9}
	picked := SuggestionCandidate{ActorID: "picked", RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}, Order: 8}
	interest := SuggestionCandidate{ActorID: "interest", Interests: []string{"a"}, Order: 7}
	collections3 := SuggestionCandidate{ActorID: "collections3", FeaturedInCount: 3, Order: 6}
	collections2 := SuggestionCandidate{ActorID: "collections2", FeaturedInCount: 2, PinnedCount: 5, DirectoryCount: 5, OptedIn: true, Order: 5}
	pins := SuggestionCandidate{ActorID: "pins", PinnedCount: 2, Order: 4}
	directories := SuggestionCandidate{ActorID: "directories", DirectoryCount: 2, Order: 3}
	optedIn := SuggestionCandidate{ActorID: "opted-in", OptedIn: true, Order: 2}
	friend := SuggestionCandidate{ActorID: "friend", Sources: []string{SuggestionSourceFriendsOfFriends}, FriendCount: 9, Order: 1}
	popular := SuggestionCandidate{ActorID: "popular", Sources: []string{SuggestionSourceMostFollowed}, PopularRank: 1, Order: 0}

	list := []SuggestionCandidate{popular, friend, optedIn, directories, pins, collections2, collections3, interest, picked, featured}
	slices.SortStableFunc(list, CompareSuggestionCandidates)

	order := make([]string, 0, len(list))
	for _, candidate := range list {
		order = append(order, candidate.ActorID)
	}

	require.Equal(t, []string{"featured", "picked", "interest", "collections3", "collections2", "pins", "directories", "opted-in", "friend", "popular"}, order)

	// A better language match outranks any signal
	german := SuggestionCandidate{ActorID: "match", LanguageMatch: LanguageMatchUnknown + 1, Order: 9}
	require.Negative(t, CompareSuggestionCandidates(german, collections3))

	// With no signal on either side, nothing changes
	a := SuggestionCandidate{Sources: []string{SuggestionSourceMostFollowed}, Order: 0}
	b := SuggestionCandidate{Sources: []string{SuggestionSourceMostFollowed}, Order: 1}
	require.Negative(t, CompareSuggestionCandidates(a, b))
}

// TestSuggestionCandidate_Signals needs two collections for the reason, and never counts a pin, a directory, or an opt-in as one
func TestSuggestionCandidate_Signals(t *testing.T) {

	require.False(t, SuggestionCandidate{FeaturedInCount: 1}.HasReason())
	require.True(t, SuggestionCandidate{FeaturedInCount: SuggestionMinCollections}.HasReason())
	require.False(t, SuggestionCandidate{PinnedCount: 5, DirectoryCount: 5, OptedIn: true}.HasReason())

	require.True(t, SuggestionCandidate{FeaturedInCount: 2}.IsInterestOnly())
	require.False(t, SuggestionCandidate{FeaturedInCount: 2, Sources: []string{SuggestionSourceMostFollowed}}.IsInterestOnly())
	require.False(t, SuggestionCandidate{FeaturedInCount: 1}.IsInterestOnly())

	require.False(t, SuggestionCandidate{}.HasSignals())
	require.True(t, SuggestionCandidate{OptedIn: true}.HasSignals())
}

// TestSuggestionSignalReason names collections first, then directories, and nothing for a pin or an opt-in
func TestSuggestionSignalReason(t *testing.T) {

	require.Equal(t, "Featured in 3 collections", SuggestionSignalReason(3, 2))
	require.Equal(t, "Featured in 1 collection", SuggestionSignalReason(1, 0))
	require.Equal(t, "Listed in 2 directories", SuggestionSignalReason(0, 2))
	require.Equal(t, "Listed in 1 directory", SuggestionSignalReason(0, 1))
	require.Equal(t, "", SuggestionSignalReason(0, 0))
}
