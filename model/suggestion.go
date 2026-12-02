package model

import (
	"slices"
	"strconv"
	"strings"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Mastodon's reasons for a follow suggestion (the Suggestion entity's `sources`, Mastodon 4.3+).  These are the
// only values a client is ever sent: Tusky and others decode `sources` as an enum, and an unknown value can
// fail the whole response, so a reason Mastodon has no name for travels only in Emissary's own extension.
// https://docs.joinmastodon.org/entities/Suggestion/#sources
const (
	SuggestionSourceFeatured                  = "featured"                     // Manually recommended by the site's own staff
	SuggestionSourceMostFollowed              = "most_followed"                // Followed by many people
	SuggestionSourceMostInteractions          = "most_interactions"            // Many reblogs and favourites lately
	SuggestionSourceSimilarToRecentlyFollowed = "similar_to_recently_followed" // Like the accounts the User followed lately
	SuggestionSourceFriendsOfFriends          = "friends_of_friends"           // Followed by people the User follows
)

// Mastodon's deprecated single reason (the Suggestion entity's `source`), which clients older than 4.3 still read
const (
	SuggestionLegacySourceStaff            = "staff"
	SuggestionLegacySourcePastInteractions = "past_interactions"
	SuggestionLegacySourceGlobal           = "global"
)

// suggestionSourceOrder is every value `sources` may hold, in the order they are listed
var suggestionSourceOrder = []string{
	SuggestionSourceFeatured,
	SuggestionSourceMostFollowed,
	SuggestionSourceMostInteractions,
	SuggestionSourceSimilarToRecentlyFollowed,
	SuggestionSourceFriendsOfFriends,
}

// IsSuggestionSource returns TRUE for one of Mastodon's five `sources` values, and FALSE for anything else
func IsSuggestionSource(value string) bool {
	return slices.Contains(suggestionSourceOrder, value)
}

// SuggestionSources returns the provided reasons as Mastodon's `sources`: only Mastodon's own five values, each
// once, in a fixed order, and never nil, so an account with no standard reason is sent `[]`.
func SuggestionSources(values []string) []string {

	result := make([]string, 0, len(values))

	for _, source := range suggestionSourceOrder {
		if slices.Contains(values, source) {
			result = append(result, source)
		}
	}

	return result
}

// SuggestionLegacySource maps `sources` to the deprecated `source` as Mastodon's own serializer does
// (REST::SuggestionSerializer#source), which reads the FIRST source: featured is staff; most_followed and
// most_interactions are global; similar_to_recently_followed and friends_of_friends are past_interactions.
// Mastodon sends null for an account with no source, which older clients cannot decode, so an empty list
// (an account suggested only for a reason Mastodon cannot name) falls back to global.  Pass `sources` as
// SuggestionSources returns it, so that "first" is the same every time.
func SuggestionLegacySource(sources []string) string {

	if len(sources) == 0 {
		return SuggestionLegacySourceGlobal
	}

	switch sources[0] {

	case SuggestionSourceFeatured:
		return SuggestionLegacySourceStaff

	case SuggestionSourceSimilarToRecentlyFollowed, SuggestionSourceFriendsOfFriends:
		return SuggestionLegacySourcePastInteractions
	}

	return SuggestionLegacySourceGlobal
}

// SuggestionRecommendedByMax is the most publications a suggestion names as recommending it
const SuggestionRecommendedByMax = 5

// SuggestionCandidate is one account that may be suggested to a User, with every reason found for it.  The
// suggestion service builds one per account, merging every source that names it.
type SuggestionCandidate struct {
	ActorID       string               // The account's ActivityPub actor id (a local User's ActivityPubURL, or a remote actor's id)
	LocalUserID   primitive.ObjectID   // The local User, when the account is on this server; zero otherwise
	Sources       []string             // Mastodon's reasons that apply (SuggestionSource* constants only)
	RecommendedBy []primitive.ObjectID // The publications the User follows or subscribes to whose Recommends lists include it, in order
	FriendCount   int                  // How many local accounts the User follows publicly follow it
	PopularRank   int                  // Its rank among FediDB's popular accounts (1 is first); 0 when not ranked
	Order         int                  // When it was first found, so that equal candidates keep a stable order
}

// IsLocal returns TRUE when the candidate is a User on this server
func (candidate SuggestionCandidate) IsLocal() bool {
	return !candidate.LocalUserID.IsZero()
}

// HasSource returns TRUE when the candidate carries the provided standard reason
func (candidate SuggestionCandidate) HasSource(source string) bool {
	return slices.Contains(candidate.Sources, source)
}

// WireSources returns the reasons sent in Mastodon's `sources`, which is never empty for a candidate that has
// any reason.  A publication's Recommends list is a person's hand-picked list, which is the nearest of
// Mastodon's five values to `featured`, so a candidate on one is sent `featured` even when the site's own
// staff did not pick it.  Mastodon never sends an empty `sources`, and some clients show nothing for one.
// Sorting still reads Sources, so only a staff pick sorts as one.
func (candidate SuggestionCandidate) WireSources() []string {

	sources := slices.Clone(candidate.Sources)

	if len(candidate.RecommendedBy) > 0 {
		sources = append(sources, SuggestionSourceFeatured)
	}

	return SuggestionSources(sources)
}

// AddSource adds a standard reason, once.  Anything that is not one of Mastodon's five values is ignored.
func (candidate *SuggestionCandidate) AddSource(source string) {

	if !IsSuggestionSource(source) || candidate.HasSource(source) {
		return
	}

	candidate.Sources = append(candidate.Sources, source)
}

// AddRecommendedBy records a publication whose list includes the candidate, once
func (candidate *SuggestionCandidate) AddRecommendedBy(publicationID primitive.ObjectID) {

	if publicationID.IsZero() || slices.Contains(candidate.RecommendedBy, publicationID) {
		return
	}

	candidate.RecommendedBy = append(candidate.RecommendedBy, publicationID)
}

// CompareSuggestionCandidates orders candidates as they are suggested: staff picks first, then the most
// recommending publications, then the most friends who follow it, then FediDB's popular accounts by their
// rank, and finally the order in which they were found.
func CompareSuggestionCandidates(a SuggestionCandidate, b SuggestionCandidate) int {

	if aFeatured, bFeatured := a.HasSource(SuggestionSourceFeatured), b.HasSource(SuggestionSourceFeatured); aFeatured != bFeatured {
		if aFeatured {
			return -1
		}
		return 1
	}

	if len(a.RecommendedBy) != len(b.RecommendedBy) {
		return len(b.RecommendedBy) - len(a.RecommendedBy)
	}

	if a.FriendCount != b.FriendCount {
		return b.FriendCount - a.FriendCount
	}

	if aPopular, bPopular := a.HasSource(SuggestionSourceMostFollowed), b.HasSource(SuggestionSourceMostFollowed); aPopular != bPopular {
		if aPopular {
			return -1
		}
		return 1
	}

	if a.PopularRank != b.PopularRank {
		// An unranked account (0) goes after every ranked one
		if a.PopularRank == 0 {
			return 1
		}
		if b.PopularRank == 0 {
			return -1
		}
		return a.PopularRank - b.PopularRank
	}

	return a.Order - b.Order
}

// SuggestionReason returns the plain-text sentence that names the publications recommending an account, such
// as "Recommended by The Slow Hour" or "Recommended by The Slow Hour, Field Notes, and 3 others".  `total` is
// how many publications recommend it, which may be more than the names given.
func SuggestionReason(names []string, total int) string {

	names = slices.DeleteFunc(slices.Clone(names), func(name string) bool { return strings.TrimSpace(name) == "" })
	total = max(total, len(names))

	if len(names) == 0 {
		return ""
	}

	others := total - len(names)

	switch {

	case (len(names) == 1) && (others == 0):
		return "Recommended by " + names[0]

	case (len(names) == 2) && (others == 0):
		return "Recommended by " + names[0] + " and " + names[1]

	case others == 0:
		return "Recommended by " + strings.Join(names[:len(names)-1], ", ") + ", and " + names[len(names)-1]

	case others == 1:
		return "Recommended by " + strings.Join(names, ", ") + ", and 1 other"
	}

	return "Recommended by " + strings.Join(names, ", ") + ", and " + strconv.Itoa(others) + " others"
}
