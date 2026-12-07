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

// SuggestionMinCollections is how many different publications' lists must include an account for that alone to
// suggest it.  One list is one person's taste, and an empty-interest User would be handed a firehose of it.
const SuggestionMinCollections = 2

// SuggestionRecommendedByMax is the most publications a suggestion names as recommending it
const SuggestionRecommendedByMax = 5

// SuggestionCandidate is one account that may be suggested to a User, with every reason found for it.  The
// suggestion service builds one per account, merging every source that names it.
type SuggestionCandidate struct {
	ActorID          string               // The account's ActivityPub actor id (a local User's ActivityPubURL, or a remote actor's id)
	LocalUserID      primitive.ObjectID   // The local User, when the account is on this server; zero otherwise
	Sources          []string             // Mastodon's reasons that apply (SuggestionSource* constants only)
	RecommendedBy    []primitive.ObjectID // The publications the User follows or subscribes to whose Recommends lists include it, in order
	FriendCount      int                  // How many local accounts the User follows publicly follow it
	PopularRank      int                  // Its rank among FediDB's popular accounts (1 is first); 0 when not ranked
	Interests        []string             // The hashtags the User follows whose topic the account features (the same tag or a synonym), in the User's spelling and follow order (Emissary's extension only)
	RelatedInterests []string             // The hashtags the User follows whose topic is only related to one the account features, and not also in Interests (Emissary's extension only)
	ActiveUntil      int64                // Unix seconds until which a remote account counts as active (RemoteProfile.ActiveUntil); 0 for a local account
	Languages        []string             // The languages the account writes in, when known (RemoteProfile.Languages, or a local User's PreferredLanguages) (Emissary's extension only)
	LanguageMatch    int                  // How Languages compare with the reader's (LanguageMatch* constants); LanguageMatchUnknown when either side names none
	FeaturedInCount  int                  // How many public, discoverable publications' Recommends lists on this server include it (Emissary's extension only)
	PinnedCount      int                  // How many posts it pins, when known (Emissary's extension only)
	DirectoryCount   int                  // How many directories and discovery lists, other than FediDB's, list it (Emissary's extension only)
	OptedIn          bool                 // TRUE when it publishes both discoverable and indexable as TRUE (Emissary's extension only)
	Order            int                  // When it was first found, so that equal candidates keep a stable order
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

// AddInterest records a hashtag the User follows that the account features, once (compared without regard to
// case).  It never adds a value to Sources: Mastodon has no name for this reason.
func (candidate *SuggestionCandidate) AddInterest(name string) {

	name = strings.TrimSpace(name)

	if name == "" {
		return
	}

	for _, existing := range candidate.Interests {
		if strings.EqualFold(existing, name) {
			return
		}
	}

	candidate.Interests = append(candidate.Interests, name)
}

// AddRelatedInterest records a hashtag the User follows whose topic is only related to one the account
// features, once (compared without regard to case), unless it is already a full interest
func (candidate *SuggestionCandidate) AddRelatedInterest(name string) {

	name = strings.TrimSpace(name)

	if name == "" {
		return
	}

	for _, existing := range append(slices.Clone(candidate.Interests), candidate.RelatedInterests...) {
		if strings.EqualFold(existing, name) {
			return
		}
	}

	candidate.RelatedInterests = append(candidate.RelatedInterests, name)
}

// HasInterests returns TRUE when the account features a topic the User follows, or one related to it
func (candidate SuggestionCandidate) HasInterests() bool {
	return (len(candidate.Interests) > 0) || (len(candidate.RelatedInterests) > 0)
}

// IsWidelyFeatured returns TRUE when enough publications' lists include the account (SuggestionMinCollections)
// for that to be a reason to suggest it
func (candidate SuggestionCandidate) IsWidelyFeatured() bool {
	return candidate.FeaturedInCount >= SuggestionMinCollections
}

// HasSignals returns TRUE when the candidate carries any of the ranking signals Emissary's extension names
func (candidate SuggestionCandidate) HasSignals() bool {
	return (candidate.FeaturedInCount > 0) || (candidate.PinnedCount > 0) || (candidate.DirectoryCount > 0) || candidate.OptedIn
}

// IsInterestOnly returns TRUE when the account's only reason is one Mastodon has no name for (the User's
// interests, or being in many collections): no Mastodon source, and no publication's pick.  Such a candidate
// reaches only clients that ask for it.
func (candidate SuggestionCandidate) IsInterestOnly() bool {
	return (candidate.HasInterests() || candidate.IsWidelyFeatured()) && (len(candidate.Sources) == 0) && (len(candidate.RecommendedBy) == 0)
}

// HasReason returns TRUE when the candidate carries any reason at all.  A pinned post, a directory listing, or
// an opt-in is never a reason by itself: those only rank accounts that are suggested for another one.
func (candidate SuggestionCandidate) HasReason() bool {
	return (len(candidate.Sources) > 0) || (len(candidate.RecommendedBy) > 0) || candidate.HasInterests() || candidate.IsWidelyFeatured()
}

// AddRecommendedBy records a publication whose list includes the candidate, once
func (candidate *SuggestionCandidate) AddRecommendedBy(publicationID primitive.ObjectID) {

	if publicationID.IsZero() || slices.Contains(candidate.RecommendedBy, publicationID) {
		return
	}

	candidate.RecommendedBy = append(candidate.RecommendedBy, publicationID)
}

// CompareSuggestionCandidates orders candidates as they are suggested: staff picks first, then the most
// recommending publications, then the most of the User's followed hashtags it features, then the reader's
// languages (a known match first, unknown neutral, a known other language last), then the most collections that
// feature it, the most pinned posts, the most directories that list it, and one that opted in to being found,
// then the most recently active (between two with interests), then the most friends who follow it, then FediDB's popular
// accounts by their rank, and finally the order in which they were found.  A candidate list built without
// interests carries none, so the interest steps never separate two of its candidates.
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

	if len(a.Interests) != len(b.Interests) {
		return len(b.Interests) - len(a.Interests)
	}

	// A related topic counts only after every same-topic match
	if len(a.RelatedInterests) != len(b.RelatedInterests) {
		return len(b.RelatedInterests) - len(a.RelatedInterests)
	}

	// As relevant by topic: one in a language the reader reads first, and one known to be in another last
	if a.LanguageMatch != b.LanguageMatch {
		return b.LanguageMatch - a.LanguageMatch
	}

	// Signals that rank and explain, and never replace consent: a directory listing is not consent
	if a.FeaturedInCount != b.FeaturedInCount {
		return b.FeaturedInCount - a.FeaturedInCount
	}

	if a.PinnedCount != b.PinnedCount {
		return b.PinnedCount - a.PinnedCount
	}

	if a.DirectoryCount != b.DirectoryCount {
		return b.DirectoryCount - a.DirectoryCount
	}

	if a.OptedIn != b.OptedIn {
		if a.OptedIn {
			return -1
		}
		return 1
	}

	// Two candidates with as many matched interests: the more recently active first
	if a.HasInterests() && b.HasInterests() && (a.ActiveUntil != b.ActiveUntil) {
		if a.ActiveUntil > b.ActiveUntil {
			return -1
		}
		return 1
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

// SuggestionSignalReason returns the plain-text sentence for an account suggested on the strength of where it
// is listed, such as "Featured in 3 collections" or "Listed in 2 directories", or "" when neither applies.  A
// pinned post or an opt-in alone is a fact to show, not a reason.
func SuggestionSignalReason(featuredIn int, directories int) string {

	switch {

	case featuredIn == 1:
		return "Featured in 1 collection"

	case featuredIn > 1:
		return "Featured in " + strconv.Itoa(featuredIn) + " collections"

	case directories == 1:
		return "Listed in 1 directory"

	case directories > 1:
		return "Listed in " + strconv.Itoa(directories) + " directories"
	}

	return ""
}

// SuggestionRelatedInterestReason returns the plain-text sentence for an account whose topics are only related
// to the hashtags the User follows, naming the first
func SuggestionRelatedInterestReason(names []string) string {

	for _, name := range names {
		if name = strings.TrimLeft(strings.TrimSpace(name), "#"); name != "" {
			return "Related to your interest in #" + name
		}
	}

	return ""
}

// SuggestionInterestReason returns the plain-text sentence that names the hashtags the User follows that an
// account features, such as "Based on your interest in #writing" or "Based on your interests in #writing,
// #poetry, and #books".  The names are written as given, each with one "#".
func SuggestionInterestReason(names []string) string {

	tags := make([]string, 0, len(names))

	for _, name := range names {
		if name = strings.TrimLeft(strings.TrimSpace(name), "#"); name != "" {
			tags = append(tags, "#"+name)
		}
	}

	switch len(tags) {

	case 0:
		return ""

	case 1:
		return "Based on your interest in " + tags[0]

	case 2:
		return "Based on your interests in " + tags[0] + " and " + tags[1]
	}

	return "Based on your interests in " + strings.Join(tags[:len(tags)-1], ", ") + ", and " + tags[len(tags)-1]
}
