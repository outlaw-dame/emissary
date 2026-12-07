package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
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

		_, err := authorizeSuggestions(nil, request, hasSuggestionsScope)
		require.Error(t, err, header)
		require.Equal(t, http.StatusUnauthorized, derp.ErrorCode(err), header)
	}
}

// TestHasDismissScope accepts only the write scopes Mastodon's dismissal accepts: a read-only token may not
// change what is suggested
func TestHasDismissScope(t *testing.T) {

	require.True(t, hasDismissScope([]string{"write"}))
	require.True(t, hasDismissScope([]string{"read", "write:accounts"}))

	require.False(t, hasDismissScope(nil))
	require.False(t, hasDismissScope([]string{"read"}))
	require.False(t, hasDismissScope([]string{"read:accounts", "write:statuses", "follow"}))
}

// TestCheckSuggestionsAuthorization refuses a token without the scope with 403, and one with no User with 422
func TestCheckSuggestionsAuthorization(t *testing.T) {

	userID := primitive.NewObjectID()

	_, err := checkSuggestionsAuthorization(model.Authorization{UserID: userID, Scope: "read"}, hasDismissScope)
	require.Equal(t, http.StatusForbidden, derp.ErrorCode(err), "a read-only token cannot dismiss")

	_, err = checkSuggestionsAuthorization(model.Authorization{Scope: "write"}, hasDismissScope)
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err), "an application token has no User")

	auth, err := checkSuggestionsAuthorization(model.Authorization{UserID: userID, Scope: "read write:accounts"}, hasDismissScope)
	require.NoError(t, err)
	require.Equal(t, userID, auth.UserID)

	_, err = checkSuggestionsAuthorization(model.Authorization{UserID: userID, Scope: "write"}, hasSuggestionsScope)
	require.Equal(t, http.StatusForbidden, derp.ErrorCode(err), "a write-only token cannot list")
}

// TestAnswerSuggestionsRefusal answers 401, 403, and 422 directly in Mastodon's JSON shape, and returns anything
// else, so only a real failure reaches the error log
func TestAnswerSuggestionsRefusal(t *testing.T) {

	for _, code := range []int{http.StatusUnauthorized, http.StatusForbidden, http.StatusUnprocessableEntity} {

		recorder := httptest.NewRecorder()
		ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v2/suggestions", nil), recorder)

		err := answerSuggestionsRefusal(ctx, derp.Forbidden("test", "Refused", derp.WithCode(code)), "test")
		require.NoError(t, err, code)
		require.Equal(t, code, recorder.Code)
		require.JSONEq(t, `{"error":"Refused"}`, recorder.Body.String())
	}

	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodGet, "/api/v2/suggestions", nil), recorder)

	err := answerSuggestionsRefusal(ctx, derp.Internal("test", "Database is down"), "test")
	require.Error(t, err)
	require.Equal(t, http.StatusInternalServerError, derp.ErrorCode(err))
	require.False(t, ctx.Response().Committed, "a server failure is left to the error handler")
}

// TestIsDismissableURL records only absolute web addresses of reasonable length
func TestIsDismissableURL(t *testing.T) {

	require.True(t, isDismissableURL("https://remote.example/users/a"))
	require.True(t, isDismissableURL("http://remote.example/users/a"))

	require.False(t, isDismissableURL(""))
	require.False(t, isDismissableURL("mailto:a@remote.example"))
	require.False(t, isDismissableURL("javascript:alert(1)"))
	require.False(t, isDismissableURL("urn:uuid:1234"))
	require.False(t, isDismissableURL("https:///path-only"))
	require.False(t, isDismissableURL("https://user:pass@remote.example/users/a"))
	require.False(t, isDismissableURL("https://remote.example/"+strings.Repeat("a", suggestionsMaxURL)))
}

// TestSuggestionsOffset reads Mastodon's offset, refusing negatives and anything past the end
func TestSuggestionsOffset(t *testing.T) {

	for value, expected := range map[string]int{"": 0, "x": 0, "-5": 0, "0": 0, "40": 40, "1000": 1000} {
		offset, ok := suggestionsOffset(value)
		require.True(t, ok, value)
		require.Equal(t, expected, offset, value)
	}

	_, ok := suggestionsOffset("1001")
	require.False(t, ok, "past the furthest page, the list is empty")
}

// TestDescribeSuggestions describes only the page at first, and tops it up when bots are dropped
func TestDescribeSuggestions(t *testing.T) {

	candidates := make([]model.SuggestionCandidate, 0)
	for _, id := range []string{"a", "bot1", "b", "bot2", "c", "d", "e"} {
		candidates = append(candidates, model.SuggestionCandidate{ActorID: id, Sources: []string{model.SuggestionSourceMostFollowed}})
	}

	described := make([]int, 0)

	describe := func(batch []model.SuggestionCandidate) (map[string]object.Account, map[primitive.ObjectID]object.Account) {
		described = append(described, len(batch))
		accounts := make(map[string]object.Account)
		for _, candidate := range batch {
			accounts[candidate.ActorID] = object.Account{ID: candidate.ActorID, Bot: strings.HasPrefix(candidate.ActorID, "bot")}
		}
		return accounts, nil
	}

	result := describeSuggestions(candidates, 3, describe)
	require.Len(t, result, 3)
	require.Equal(t, "a", result[0].Account.ID)
	require.Equal(t, "b", result[1].Account.ID)
	require.Equal(t, "c", result[2].Account.ID)
	require.Equal(t, []int{3, 1, 1}, described, "the first round describes the page alone, later rounds only what was dropped")

	// No bots: one round, exactly the page
	described = described[:0]
	result = describeSuggestions(candidates[4:], 2, describe)
	require.Len(t, result, 2)
	require.Equal(t, []int{2}, described)

	// Nothing left to describe
	require.Empty(t, describeSuggestions(nil, 5, describe))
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

	// A publication's pick: a person's hand-picked list, sent as featured (never an empty `sources`), so staff
	require.Equal(t, "staff", result[1].Source)
	require.Equal(t, []string{"featured"}, result[1].Sources)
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
	require.Equal(t, []any{"featured"}, decoded["sources"], "sources is never empty")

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

	page, next = endorsementPage(items, "unknown", 10)
	require.Empty(t, page, "an unknown cursor ends the list, never restarts it")
	require.Equal(t, "", next)

	page, _ = endorsementPage(items, primitive.NewObjectID().Hex(), 10)
	require.Empty(t, page, "a cursor for a row removed since the last page ends the list")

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

// TestSuggestionsIncludeInterests reads Emissary's opt-in parameter, and nothing else turns it on
func TestSuggestionsIncludeInterests(t *testing.T) {

	for _, value := range []string{"true", "TRUE", " 1 ", "on"} {
		require.True(t, suggestionsIncludeInterests(value), value)
	}

	for _, value := range []string{"", "false", "0", "yes please", "interests"} {
		require.False(t, suggestionsIncludeInterests(value), value)
	}
}

// interestTestCandidates returns one candidate of each kind that interests can touch
func interestTestCandidates(paper primitive.ObjectID) ([]model.SuggestionCandidate, map[string]object.Account, map[primitive.ObjectID]object.Account) {

	candidates := []model.SuggestionCandidate{
		{ActorID: "https://remote.example/users/picked", Sources: []string{}, RecommendedBy: []primitive.ObjectID{paper}, Interests: []string{"Writing"}},
		{ActorID: "https://remote.example/users/writer", Sources: []string{}, Interests: []string{"Writing", "poetry"}},
		{ActorID: "https://remote.example/users/friend", Sources: []string{model.SuggestionSourceFriendsOfFriends}, Interests: []string{"poetry"}},
		{ActorID: "https://remote.example/users/popular", Sources: []string{model.SuggestionSourceMostFollowed}},
	}

	accounts := map[string]object.Account{
		"https://remote.example/users/picked":  {ID: "u_picked", Username: "picked"},
		"https://remote.example/users/writer":  {ID: "u_writer", Username: "writer"},
		"https://remote.example/users/friend":  {ID: "u_friend", Username: "friend"},
		"https://remote.example/users/popular": {ID: "u_popular", Username: "popular"},
	}

	publications := map[primitive.ObjectID]object.Account{
		paper: {ID: "paper", Username: "paper", DisplayName: "The Slow Hour"},
	}

	return candidates, accounts, publications
}

// TestBuildSuggestions_InterestsOptedIn sends an interest-only account with an empty `sources`, `source: global`,
// and the matched tags in the extension; an account that also has a Mastodon source keeps it and gains them
func TestBuildSuggestions_InterestsOptedIn(t *testing.T) {

	candidates, accounts, publications := interestTestCandidates(primitive.NewObjectID())
	result := buildSuggestions(suggestionsForClient(candidates, true), accounts, publications, 40)
	require.Len(t, result, 4)

	// A publication's pick names the publication, and still lists the interests
	require.Equal(t, []string{"featured"}, result[0].Sources)
	require.Equal(t, "Recommended by The Slow Hour", result[0].Emissary.Reason)
	require.Equal(t, []string{"Writing"}, result[0].Emissary.Interests)

	// Interest only: no value Mastodon does not define
	require.Equal(t, "global", result[1].Source)
	require.Equal(t, []string{}, result[1].Sources)
	require.Equal(t, []string{"Writing", "poetry"}, result[1].Emissary.Interests)
	require.Equal(t, "Based on your interests in #Writing and #poetry", result[1].Emissary.Reason)

	encoded, err := json.Marshal(result[1])
	require.NoError(t, err)

	decoded := map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.Equal(t, []any{}, decoded["sources"], "an empty list, never null and never an invented value")
	require.Equal(t, "global", decoded["source"])

	extension := decoded["emissary"].(map[string]any)
	require.ElementsMatch(t, []string{"interests", "topics", "reason"}, keys(extension), "no empty recommended_by or related_interests")
	require.Equal(t, []any{"writing", "poetry"}, extension["topics"], "each matched hashtag through its topic")
	require.Equal(t, []any{"Writing", "poetry"}, extension["interests"])

	// A friends_of_friends account keeps its source and gains its interests
	require.Equal(t, []string{"friends_of_friends"}, result[2].Sources)
	require.Equal(t, "past_interactions", result[2].Source)
	require.Equal(t, []string{"poetry"}, result[2].Emissary.Interests)
	require.Equal(t, "Based on your interest in #poetry", result[2].Emissary.Reason)

	require.Nil(t, result[3].Emissary)
}

// TestBuildSuggestions_InterestsNotRequested leaves out every interest-only account, and every interest, so a
// client that did not ask receives what it received before interests existed
func TestBuildSuggestions_InterestsNotRequested(t *testing.T) {

	candidates, accounts, publications := interestTestCandidates(primitive.NewObjectID())

	// The same candidates with no interest at all, as Query returns them without the flag
	plain := make([]model.SuggestionCandidate, 0)
	for _, candidate := range candidates {
		if !candidate.IsInterestOnly() {
			candidate.Interests = nil
			plain = append(plain, candidate)
		}
	}

	withInterests, err := json.Marshal(buildSuggestions(suggestionsForClient(candidates, false), accounts, publications, 40))
	require.NoError(t, err)

	without, err := json.Marshal(buildSuggestions(plain, accounts, publications, 40))
	require.NoError(t, err)

	require.Equal(t, string(without), string(withInterests), "byte-for-byte the answer without interests")
	require.NotContains(t, string(withInterests), "interests")
	require.NotContains(t, string(withInterests), "u_writer")
	require.Contains(t, string(withInterests), `"recommended_by"`, "a publication's pick still names its publication")
}

// TestBuildSuggestions_Signals names collections, pins, listings, and an opt-in in the extension only, keeps
// `sources` to Mastodon's own values, and leaves every one out for a client that did not ask for interests
func TestBuildSuggestions_Signals(t *testing.T) {

	accounts := map[string]object.Account{
		"https://remote.example/users/many":  {ID: "many", Username: "many"},
		"https://remote.example/users/plain": {ID: "plain", Username: "plain"},
		"https://remote.example/users/pins":  {ID: "pins", Username: "pins"},
	}

	candidates := []model.SuggestionCandidate{
		{ActorID: "https://remote.example/users/many", FeaturedInCount: 3, PinnedCount: 2, DirectoryCount: 1, OptedIn: true, Order: 0},
		{ActorID: "https://remote.example/users/plain", Sources: []string{model.SuggestionSourceMostFollowed}, Order: 1},
		{ActorID: "https://remote.example/users/pins", Sources: []string{model.SuggestionSourceMostFollowed}, PinnedCount: 4, Order: 2},
	}

	asked := buildSuggestions(suggestionsForClient(slices.Clone(candidates), true), accounts, nil, 40)
	require.Len(t, asked, 3)

	require.Equal(t, []string{}, asked[0].Sources, "no value Mastodon does not define")
	require.Equal(t, "global", asked[0].Source)
	require.Equal(t, &suggestionExtension{FeaturedIn: 3, PinnedPosts: 2, ListedIn: 1, OptedIn: true, Reason: "Featured in 3 collections"}, asked[0].Emissary)
	require.Nil(t, asked[1].Emissary, "no signal, no extension")
	require.Equal(t, &suggestionExtension{PinnedPosts: 4}, asked[2].Emissary, "a pin is a fact, not a reason")

	encoded, err := json.Marshal(asked[0])
	require.NoError(t, err)
	decoded := map[string]any{}
	require.NoError(t, json.Unmarshal(encoded, &decoded))
	require.ElementsMatch(t, []string{"featured_in", "pinned_posts", "listed_in", "opted_in", "reason"}, keys(decoded["emissary"].(map[string]any)))

	for _, entity := range asked {
		for _, source := range entity.Sources {
			require.True(t, model.IsSuggestionSource(source), source)
		}
	}

	// Not asked: the account suggested only for its collections is not sent, and no signal is
	plain, err := json.Marshal(buildSuggestions(suggestionsForClient(slices.Clone(candidates), false), accounts, nil, 40))
	require.NoError(t, err)

	for _, name := range []string{"featured_in", "pinned_posts", "listed_in", "opted_in", "Featured in", "emissary", "https://remote.example/users/many"} {
		require.NotContains(t, string(plain), name)
	}
}
