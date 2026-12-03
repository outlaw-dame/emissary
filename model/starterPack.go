package model

import (
	"slices"
	"strings"

	"go.mongodb.org/mongo-driver/bson/primitive"
)

// A starter pack is a publication's Recommends list offered to a User because its topics match hashtags the
// User follows (Qwerty's onboarding "Your feed" step).  It is computed, never stored.  See "A starter pack is
// a Recommends list whose topic the User follows" in service/AGENTS.md.

// RecommendsTopicName returns the hashtag that describes this User's Recommends list, as the owner spelled it,
// without "#", or "" when the owner chose none or wrote something that is not a hashtag
func (user *User) RecommendsTopicName() string {

	name := strings.TrimLeft(strings.TrimSpace(user.RecommendsTopic), "#＃")

	if _, ok := NormalizeHashtag(name); !ok {
		return ""
	}

	return name
}

// StarterPackTopics returns the hashtags a User's Recommends list is about, in the owner's spelling: the list's
// own topic when the owner chose one (FEP-7aa9's `topic`, which Mastodon calls a Collection's `tag`), and
// otherwise the publication's featured hashtags, which describe what the publication itself is about
func (user *User) StarterPackTopics() []string {

	if topic := user.RecommendsTopicName(); topic != "" {
		return []string{topic}
	}

	result := make([]string, 0, FeaturedTagsMax)

	for _, tag := range user.FeaturedTags() {
		if name := strings.TrimLeft(strings.TrimSpace(tag), "#＃"); name != "" {
			result = append(result, name)
		}
	}

	return result
}

// StarterPack is one curated list of accounts offered to a User: its topics, which of the User's followed
// hashtags they match, and the accounts on it that may be suggested to this User, in the list's order.  It is
// either a local publication's Recommends list (Owner) or a pack another website publishes (Remote).  Nothing
// here is particular to Recommends lists, so a later kind of Qwerty Collection is one more source of packs.
type StarterPack struct {
	Owner          User                  // The publication that keeps the list (a local list only)
	Remote         *RemotePack           // The pack another website publishes (a remote pack only)
	Topics         []string              // The list's topics, without "#" (StarterPackTopics, or a remote pack's inferred ones)
	TopicsDerived  bool                  // TRUE when the topics were derived from the pack's name and description (model.DeriveTopics)
	TopicsInferred bool                  // TRUE when the topics were inferred from the members' featured hashtags, because nothing else names any
	MatchedTags    []string              // The User's followed hashtags that the topics match, in the User's spelling and follow order
	Members        []SuggestionCandidate // The accounts on the list that may be suggested to this User, in the list's order
}

// IsRemote returns TRUE for a pack another website publishes
func (pack StarterPack) IsRemote() bool {
	return pack.Remote != nil
}

// OwnerID returns the ID of the publication that keeps a local list, which is also the list's ID in the
// Mastodon API, or zero for a remote pack
func (pack StarterPack) OwnerID() primitive.ObjectID {

	if pack.IsRemote() {
		return primitive.NilObjectID
	}

	return pack.Owner.UserID
}

// ID returns the pack's ID: the owner's UserID for a local list, and the RemotePack's ID for a remote pack
func (pack StarterPack) ID() string {

	if pack.IsRemote() {
		return pack.Remote.RemotePackID.Hex()
	}

	return pack.Owner.UserID.Hex()
}

// Name returns the list's name, or "Recommends" when a local list's owner gave it none
func (pack StarterPack) Name() string {

	if pack.IsRemote() {
		return pack.Remote.Name
	}

	if name := strings.TrimSpace(pack.Owner.RecommendsName); name != "" {
		return name
	}

	return "Recommends"
}

// CompareStarterPacks orders starter packs best first: the most of the User's followed hashtags matched, then
// the most members, then by name (without regard to case), then by ID, so the order never depends on the
// order the database returned them in
func CompareStarterPacks(a StarterPack, b StarterPack) int {

	if len(a.MatchedTags) != len(b.MatchedTags) {
		return len(b.MatchedTags) - len(a.MatchedTags)
	}

	if len(a.Members) != len(b.Members) {
		return len(b.Members) - len(a.Members)
	}

	if order := strings.Compare(strings.ToLower(a.Name()), strings.ToLower(b.Name())); order != 0 {
		return order
	}

	return strings.Compare(a.ID(), b.ID())
}

// StarterPackReason returns a plain-text sentence saying why a pack is offered, naming the first matched hashtag
func StarterPackReason(matchedTags []string) string {
	return SuggestionInterestReason(matchedTags)
}

// starterPackMaxInferredTopics bounds the topics inferred for a pack that names none
const starterPackMaxInferredTopics = 5

// StarterPackMinTopicMembers is how many of a pack's members must feature a hashtag before it counts as one
// of the pack's inferred topics: one member's interest says nothing about the pack
const StarterPackMinTopicMembers = 2

// InferStarterPackTopics returns the hashtags that at least StarterPackMinTopicMembers of a pack's members
// feature, most featured first (then alphabetically), at most starterPackMaxInferredTopics, each in the first
// spelling found.  Each list is one member's featured hashtags; a member's repeats count once.
func InferStarterPackTopics(memberTags [][]string) []string {

	counts := make(map[string]int)
	spelling := make(map[string]string)

	for _, tags := range memberTags {

		seen := make(map[string]bool, len(tags))

		for _, tag := range tags {

			value, ok := NormalizeHashtag(tag)

			if !ok || seen[value] {
				continue
			}

			seen[value] = true
			counts[value]++

			if _, exists := spelling[value]; !exists {
				spelling[value] = strings.TrimLeft(strings.TrimSpace(tag), "#＃")
			}
		}
	}

	values := make([]string, 0, len(counts))

	for value, count := range counts {
		if count >= StarterPackMinTopicMembers {
			values = append(values, value)
		}
	}

	slices.SortFunc(values, func(a string, b string) int {
		if counts[a] != counts[b] {
			return counts[b] - counts[a]
		}
		return strings.Compare(a, b)
	})

	if len(values) > starterPackMaxInferredTopics {
		values = values[:starterPackMaxInferredTopics]
	}

	result := make([]string, 0, len(values))

	for _, value := range values {
		result = append(result, spelling[value])
	}

	return result
}
