package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestHasSuggestionsScope accepts the scopes Mastodon's suggestions endpoints accept, and nothing narrower
func TestHasSuggestionsScope(t *testing.T) {

	require.True(t, hasSuggestionsScope([]string{"read"}))
	require.True(t, hasSuggestionsScope([]string{"write", "read:accounts"}))

	require.False(t, hasSuggestionsScope(nil))
	require.False(t, hasSuggestionsScope([]string{"write", "follow", "push"}))
	require.False(t, hasSuggestionsScope([]string{"read:statuses", "read:follows"}))
	require.False(t, hasSuggestionsScope([]string{"profile"}))
}

// TestAuthorizeSuggestions_RefusesWithoutBearer refuses a request with no Bearer token before reading anything,
// which is why a nil Factory is safe here
func TestAuthorizeSuggestions_RefusesWithoutBearer(t *testing.T) {

	for _, header := range []string{"", "Basic dXNlcjpwYXNz", "Bearer"} {

		request := httptest.NewRequest(http.MethodGet, "/api/v2/suggestions", nil)

		if header != "" {
			request.Header.Set("Authorization", header)
		}

		_, err := authorizeSuggestions(nil, request)
		require.Error(t, err, header)
		require.Equal(t, http.StatusUnauthorized, derp.ErrorCode(err), header)
	}
}

// TestSuggestionsLimit keeps the limit within Mastodon's bounds
func TestSuggestionsLimit(t *testing.T) {
	require.Equal(t, 40, suggestionsLimit(""))
	require.Equal(t, 40, suggestionsLimit("zero"))
	require.Equal(t, 40, suggestionsLimit("-3"))
	require.Equal(t, 5, suggestionsLimit("5"))
	require.Equal(t, 80, suggestionsLimit("80"))
	require.Equal(t, 80, suggestionsLimit("500"))
}

// TestBuildSuggestions_Shape pins the JSON of one Suggestion of each kind: a standard one with no extension, a
// publication's pick with the extension, and the deprecated `source` for each
func TestBuildSuggestions_Shape(t *testing.T) {

	paper := primitive.NewObjectID()
	other := primitive.NewObjectID()

	candidates := []model.SuggestionCandidate{
		{ActorID: "https://remote.example/users/staffpick", Sources: []string{model.SuggestionSourceFeatured, model.SuggestionSourceFriendsOfFriends}},
		{ActorID: "https://remote.example/users/picked", Sources: []string{}, RecommendedBy: []primitive.ObjectID{paper, other}},
		{ActorID: "https://remote.example/users/friend", Sources: []string{model.SuggestionSourceFriendsOfFriends}},
	}

	accounts := map[string]object.Account{
		"https://remote.example/users/staffpick": {ID: "u_staff", Username: "staff"},
		"https://remote.example/users/picked":    {ID: "u_picked", Username: "picked"},
		"https://remote.example/users/friend":    {ID: "u_friend", Username: "friend"},
	}

	publications := map[primitive.ObjectID]object.Account{
		paper: {ID: "paper", Username: "paper", DisplayName: "The Slow Hour"},
		other: {ID: "other", Username: "fieldnotes"},
	}

	result := buildSuggestions(candidates, accounts, publications, 40)
	require.Len(t, result, 3)

	// A staff pick that friends also follow: staff, with both sources, and no extension
	require.Equal(t, "staff", result[0].Source)
	require.Equal(t, []string{"featured", "friends_of_friends"}, result[0].Sources)
	require.Nil(t, result[0].Emissary)

	// A publication's pick: no standard source, so `sources` is empty and `source` falls back to global
	require.Equal(t, "global", result[1].Source)
	require.Equal(t, []string{}, result[1].Sources)
	require.NotNil(t, result[1].Emissary)
	require.Equal(t, "Recommended by The Slow Hour and fieldnotes", result[1].Emissary.Reason)
	require.Len(t, result[1].Emissary.RecommendedBy, 2)

	require.Equal(t, "past_interactions", result[2].Source)

	// The wire shape
	encoded, err := json.Marshal(result[1])
	require.NoError(t, err)

	decoded := map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.ElementsMatch(t, []string{"source", "sources", "account", "emissary"}, keys(decoded))
	require.Equal(t, []any{}, decoded["sources"], "sources is an empty array, never null")

	extension := decoded["emissary"].(map[string]any)
	require.ElementsMatch(t, []string{"recommended_by", "reason"}, keys(extension))
	require.Equal(t, "paper", extension["recommended_by"].([]any)[0].(map[string]any)["id"])

	// No extension at all when nothing needs it
	encoded, err = json.Marshal(result[0])
	require.NoError(t, err)
	require.NotContains(t, string(encoded), `"emissary"`)
}

// TestBuildSuggestions_NeverSendsUnknownSources drops any value Mastodon has no name for, even if one reached
// a candidate
func TestBuildSuggestions_NeverSendsUnknownSources(t *testing.T) {

	candidates := []model.SuggestionCandidate{
		{ActorID: "https://remote.example/users/a", Sources: []string{"recommended_by", model.SuggestionSourceMostFollowed, "staff"}},
	}

	result := buildSuggestions(candidates, map[string]object.Account{"https://remote.example/users/a": {ID: "a"}}, nil, 40)
	require.Len(t, result, 1)
	require.Equal(t, []string{"most_followed"}, result[0].Sources)
	require.Equal(t, "global", result[0].Source)

	for _, suggestion := range result {
		for _, source := range suggestion.Sources {
			require.True(t, model.IsSuggestionSource(source), source)
		}
	}
}

// TestBuildSuggestions_DropsBotsAndUndescribedAndLimits leaves out bots, candidates with no Account, and
// anything past the limit, keeping the order
func TestBuildSuggestions_DropsBotsAndUndescribedAndLimits(t *testing.T) {

	candidates := []model.SuggestionCandidate{
		{ActorID: "a", Sources: []string{model.SuggestionSourceFeatured}},
		{ActorID: "bot", Sources: []string{model.SuggestionSourceFeatured}},
		{ActorID: "missing", Sources: []string{model.SuggestionSourceFeatured}},
		{ActorID: "b", Sources: []string{model.SuggestionSourceMostFollowed}},
		{ActorID: "c", Sources: []string{model.SuggestionSourceMostFollowed}},
	}

	accounts := map[string]object.Account{
		"a":   {ID: "a"},
		"bot": {ID: "bot", Bot: true},
		"b":   {ID: "b"},
		"c":   {ID: "c"},
	}

	result := buildSuggestions(candidates, accounts, nil, 2)
	require.Len(t, result, 2)
	require.Equal(t, "a", result[0].Account.ID)
	require.Equal(t, "b", result[1].Account.ID)
}

// TestSuggestionExtension_AtMostFive names at most five publications, and counts the rest in the reason
func TestSuggestionExtension_AtMostFive(t *testing.T) {

	publications := make(map[primitive.ObjectID]object.Account)
	candidate := model.SuggestionCandidate{ActorID: "x"}

	for _, name := range []string{"A", "B", "C", "D", "E", "F", "G"} {
		publicationID := primitive.NewObjectID()
		publications[publicationID] = object.Account{ID: name, DisplayName: name}
		candidate.AddRecommendedBy(publicationID)
	}

	extension := suggestionExtensionFor(candidate, publications)
	require.NotNil(t, extension)
	require.Len(t, extension.RecommendedBy, model.SuggestionRecommendedByMax)
	require.Equal(t, "Recommended by A, B, C, D, E, and 2 others", extension.Reason)

	require.Nil(t, suggestionExtensionFor(model.SuggestionCandidate{ActorID: "y"}, publications))
}

// TestEndorsementPage pages a Recommends list by the last row's ID
func TestEndorsementPage(t *testing.T) {

	items := make([]model.RecommendationItem, 5)
	for index := range items {
		items[index] = model.RecommendationItem{Recommendation: model.NewRecommendation()}
	}

	page, next := endorsementPage(items, "", 2)
	require.Equal(t, items[0:2], page)
	require.Equal(t, items[1].RecommendationID.Hex(), next)

	page, next = endorsementPage(items, next, 2)
	require.Equal(t, items[2:4], page)
	require.Equal(t, items[3].RecommendationID.Hex(), next)

	page, next = endorsementPage(items, next, 2)
	require.Equal(t, items[4:5], page)
	require.Equal(t, "", next)

	page, next = endorsementPage(items, items[4].RecommendationID.Hex(), 2)
	require.Empty(t, page)
	require.Equal(t, "", next)

	page, _ = endorsementPage(items, "unknown", 10)
	require.Equal(t, items, page, "an unknown cursor starts from the top")

	require.Equal(t, 40, endorsementsLimit(0))
	require.Equal(t, 80, endorsementsLimit(1000))
	require.Equal(t, 3, endorsementsLimit(3))
}

// keys returns a map's keys
func keys(value map[string]any) []string {
	result := make([]string, 0, len(value))
	for key := range value {
		result = append(result, key)
	}
	return result
}
