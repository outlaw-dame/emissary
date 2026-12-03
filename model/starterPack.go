package model

import (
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

// StarterPack is one Recommends list offered to a User: its owner, its topics, which of the User's followed
// hashtags they match, and the accounts on it that may be suggested to this User, in the owner's order
type StarterPack struct {
	Owner       User                  // The publication that keeps the list
	Topics      []string              // The list's topics, in the owner's spelling, without "#" (StarterPackTopics)
	MatchedTags []string              // The User's followed hashtags that the topics match, in the User's spelling and follow order
	Members     []SuggestionCandidate // The accounts on the list that may be suggested to this User, in the owner's order
}

// OwnerID returns the ID of the publication that keeps the list, which is also the list's ID in the Mastodon API
func (pack StarterPack) OwnerID() primitive.ObjectID {
	return pack.Owner.UserID
}

// Name returns the list's name, or "Recommends" when the owner gave it none
func (pack StarterPack) Name() string {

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

	return strings.Compare(a.Owner.UserID.Hex(), b.Owner.UserID.Hex())
}

// StarterPackReason returns a plain-text sentence saying why a pack is offered, naming the first matched hashtag
func StarterPackReason(matchedTags []string) string {
	return SuggestionInterestReason(matchedTags)
}
