package model

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/benpate/rosetta/schema"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestUser_StarterPackTopics reads the list's own topic first, and the publication's featured hashtags otherwise
func TestUser_StarterPackTopics(t *testing.T) {

	user := NewUser()
	user.Hashtags = []string{"Writing", "#Poetry"}
	require.Equal(t, []string{"Writing", "Poetry"}, user.StarterPackTopics())

	user.RecommendsTopic = "  #Science "
	require.Equal(t, "Science", user.RecommendsTopicName())
	require.Equal(t, []string{"Science"}, user.StarterPackTopics())

	user.RecommendsTopic = "#"
	require.Equal(t, "", user.RecommendsTopicName(), "a topic with no letter is no hashtag")
	require.Equal(t, []string{"Writing", "Poetry"}, user.StarterPackTopics())

	user.Hashtags = nil
	require.Equal(t, []string{}, user.StarterPackTopics())
}

// TestCompareStarterPacks orders by matched hashtags, then members, then name without regard to case, then ID
func TestCompareStarterPacks(t *testing.T) {

	pack := func(name string, matched int, members int) StarterPack {
		owner := NewUser()
		owner.RecommendsName = name
		result := StarterPack{Owner: owner, MatchedTags: make([]string, matched), Members: make([]SuggestionCandidate, members)}
		return result
	}

	require.Negative(t, CompareStarterPacks(pack("z", 2, 1), pack("a", 1, 50)), "matched hashtags first")
	require.Negative(t, CompareStarterPacks(pack("z", 1, 5), pack("a", 1, 4)), "then members")
	require.Negative(t, CompareStarterPacks(pack("apple", 1, 4), pack("Banana", 1, 4)), "then name, without regard to case")

	first := pack("same", 1, 1)
	second := pack("same", 1, 1)
	first.Owner.UserID = primitive.ObjectID{1}
	second.Owner.UserID = primitive.ObjectID{2}
	require.Negative(t, CompareStarterPacks(first, second), "then ID")

	require.Equal(t, "Recommends", pack("  ", 0, 0).Name(), "an unnamed list is Recommends")
}

// TestStarterPackReason names the first matched hashtags
func TestStarterPackReason(t *testing.T) {
	require.Equal(t, "Based on your interest in #Writing", StarterPackReason([]string{"Writing"}))
	require.Equal(t, "", StarterPackReason(nil))
}

// TestRecommendsCollectionJSONLD_Topic publishes the list's topic as FEP-7aa9's `topic`, a Hashtag, as Mastodon
// writes it, and a list without a topic exactly as before the field existed
func TestRecommendsCollectionJSONLD_Topic(t *testing.T) {

	user := NewUser()
	user.ProfileURL = "https://example.com/@paper"
	user.Username = "paper"
	user.AccountType = AccountTypeWriter

	without := user.RecommendsCollectionJSONLD(nil)
	require.NotContains(t, without, PropertyFeaturedCollectionTopic)
	require.Equal(t, []any{"https://www.w3.org/ns/activitystreams", ContextFeaturedCollections}, without["@context"])

	user.RecommendsTopic = "#Poetry"
	with := user.RecommendsCollectionJSONLD(nil)

	encoded, err := json.Marshal(with[PropertyFeaturedCollectionTopic])
	require.NoError(t, err)
	require.JSONEq(t, `{"type":"Hashtag","name":"#Poetry","href":"https://example.com/@paper?tag=Poetry"}`, string(encoded))
	require.Contains(t, with["@context"], ContextHashtag)
}

// TestUserSchema_RecommendsTopic accepts a topic through the schema, as the settings form writes it
func TestUserSchema_RecommendsTopic(t *testing.T) {

	user := NewUser()
	s := schema.New(UserSchema())
	require.NoError(t, s.Set(&user, "recommendsTopic", "Poetry"))
	require.Equal(t, "Poetry", user.RecommendsTopic)

	value, err := s.Get(&user, "recommendsTopic")
	require.NoError(t, err)
	require.Equal(t, "Poetry", value)

	// One hashtag, stored without "#", as the owner spelled it
	require.NoError(t, s.Set(&user, "recommendsTopic", " #Écriture "))
	require.Equal(t, "Écriture", user.RecommendsTopic)

	// Clearing it is allowed
	require.NoError(t, s.Set(&user, "recommendsTopic", ""))
	require.Equal(t, "", user.RecommendsTopic)

	// Anything that is not one hashtag is refused, and the stored value is kept
	user.RecommendsTopic = "Poetry"

	for _, invalid := range []string{"two words", "#a#b", "!!!", strings.Repeat("a", RecommendsTopicMaxLength+1)} {
		require.Error(t, s.Set(&user, "recommendsTopic", invalid), invalid)
	}

	require.Equal(t, "Poetry", user.RecommendsTopic)
}
