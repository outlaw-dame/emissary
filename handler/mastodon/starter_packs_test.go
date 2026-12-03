package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const starterPackTestHost = "https://local.example"

// starterPackTestList returns one pack, by a publication whose list is about #Poetry, with a local member, a
// remote member, and a remote member known to be a bot
func starterPackTestList() service.StarterPackList {

	owner := model.NewUser()
	owner.UserID, _ = primitive.ObjectIDFromHex("64b000000000000000000001")
	owner.Username = "paper"
	owner.DisplayName = "The Paper"
	owner.ProfileURL = starterPackTestHost + "/@paper"
	owner.AccountType = model.AccountTypeWriter
	owner.RecommendsName = "Poets we read"
	owner.RecommendsSummary = "Our favourite poets."
	owner.RecommendsTopic = "#Poetry"

	member := model.NewUser()
	member.UserID, _ = primitive.ObjectIDFromHex("64b000000000000000000002")
	member.Username = "verse"
	member.ProfileURL = starterPackTestHost + "/@verse"

	remote := "https://remote.example/users/rhyme"
	bot := "https://remote.example/users/bot"

	return service.StarterPackList{
		Packs: []model.StarterPack{{
			Owner:       owner,
			Topics:      []string{"Poetry"},
			MatchedTags: []string{"poetry"},
			Members: []model.SuggestionCandidate{
				{ActorID: member.ProfileURL, LocalUserID: member.UserID},
				{ActorID: remote},
				{ActorID: bot},
			},
		}},
		Users:    map[primitive.ObjectID]model.User{member.UserID: member},
		Profiles: map[string]model.RemoteProfile{bot: {ActorID: bot, IsBot: true}},
		Items: map[string]model.RecommendationItem{
			remote: {ActorName: "Rhyme", ActorIconURL: "https://remote.example/rhyme.png"},
		},
	}
}

// TestBuildStarterPacks describes each pack and its members from what the service loaded, leaves out a known
// bot, and names the reason
func TestBuildStarterPacks(t *testing.T) {

	packs := buildStarterPacks(starterPackTestHost, starterPackTestList())
	require.Len(t, packs, 1)

	pack := packs[0]
	require.Equal(t, "64b000000000000000000001", pack.ID)
	require.Equal(t, "Poets we read", pack.Name)
	require.Equal(t, "Our favourite poets.", pack.Description)
	require.Equal(t, []string{"Poetry"}, pack.Topics)
	require.Equal(t, []string{"poetry"}, pack.MatchedTags)
	require.Equal(t, "Based on your interest in #poetry", pack.Reason)
	require.Equal(t, "paper", pack.Account.Username)

	require.Equal(t, 2, pack.MemberCount, "the bot is left out")
	require.Len(t, pack.Accounts, 2)
	require.Equal(t, "64b000000000000000000002", pack.Accounts[0].ID, "a local member keeps its local account ID")
	require.Equal(t, model.EncodeRemoteAccountID("https://remote.example/users/rhyme"), pack.Accounts[1].ID, "a remote member's ID follows through POST /api/v1/accounts/:id/follow")
	require.Equal(t, "rhyme@remote.example", pack.Accounts[1].Acct)
	require.Equal(t, "Rhyme", pack.Accounts[1].DisplayName)

	// The wire carries every key, and a pack with nobody to show is not sent
	encoded, err := json.Marshal(pack)
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(encoded, &wire))

	for _, key := range []string{"id", "uri", "url", "name", "description", "account", "topics", "matched_tags", "reason", "members_count", "accounts"} {
		require.Contains(t, wire, key)
	}

	empty := starterPackTestList()
	empty.Packs[0].Members = []model.SuggestionCandidate{{ActorID: "https://remote.example/users/bot"}}
	require.Empty(t, buildStarterPacks(starterPackTestHost, empty))
}

// TestStarterPacksLimit defaults to 10 and caps at 20
func TestStarterPacksLimit(t *testing.T) {
	require.Equal(t, 10, starterPacksLimit(""))
	require.Equal(t, 10, starterPacksLimit("-3"))
	require.Equal(t, 10, starterPacksLimit("many"))
	require.Equal(t, 5, starterPacksLimit("5"))
	require.Equal(t, 20, starterPacksLimit("500"))
}

// TestStarterPacksScope accepts what follow suggestions and Mastodon's Collections reads accept, and nothing else
func TestStarterPacksScope(t *testing.T) {
	require.True(t, hasStarterPacksScope([]string{"read"}))
	require.True(t, hasStarterPacksScope([]string{"read:accounts"}))
	require.True(t, hasStarterPacksScope([]string{"read:collections"}))
	require.False(t, hasStarterPacksScope([]string{"write", "read:statuses"}))
	require.False(t, hasStarterPacksScope(nil))
}

// TestGetStarterPacks_RefusesWithoutAToken refuses a request with no Bearer token before anything is read
func TestGetStarterPacks_RefusesWithoutAToken(t *testing.T) {

	request := httptest.NewRequest(http.MethodGet, "/api/v1/emissary/starter_packs", nil)
	_, err := authorizeSuggestions(nil, request, hasStarterPacksScope)
	require.Error(t, err)

	// A token that is not a User's is refused like every suggestions route
	_, err = checkSuggestionsAuthorization(model.Authorization{}, hasStarterPacksScope)
	require.Error(t, err)
}

// TestBuildCollectionEntity writes Mastodon's Collection with Mastodon's values only: null where Mastodon writes
// null, the topic as a ShallowTag, and each item "accepted"
func TestBuildCollectionEntity(t *testing.T) {

	list := starterPackTestList()
	owner := list.Packs[0].Owner
	owner.IsDiscoverable = true
	owner.RecommendsSummary = ""

	accepted := model.RecommendationItem{Recommendation: model.Recommendation{
		RecommendationID: primitive.NewObjectID(),
		ActorID:          "https://remote.example/users/rhyme",
	}}
	accepted.CreateDate = 1_700_000_000_000
	accepted.UpdateDate = 1_700_000_500_000

	accounts := map[string]object.Account{accepted.ActorID: {ID: "u_rhyme"}}
	collection := buildCollectionEntity(starterPackTestHost, &owner, []model.RecommendationItem{accepted}, accounts)

	encoded, err := json.Marshal(collection)
	require.NoError(t, err)

	var wire map[string]any
	require.NoError(t, json.Unmarshal(encoded, &wire))

	require.Equal(t, "64b000000000000000000001", wire["id"])
	require.Equal(t, "64b000000000000000000001", wire["account_id"])
	require.Equal(t, "Poets we read", wire["name"])
	require.Nil(t, wire["description"], "no description is null, as Mastodon writes it")
	require.Nil(t, wire["language"], "a list whose owner set no language is null")
	require.Equal(t, true, wire["local"])
	require.Equal(t, false, wire["sensitive"])
	require.Equal(t, true, wire["discoverable"])
	require.Equal(t, map[string]any{"name": "Poetry", "url": "https://local.example/tags/Poetry"}, wire["tag"])
	require.Equal(t, float64(1), wire["item_count"])
	require.Equal(t, []any{map[string]any{
		"id": accepted.RecommendationID.Hex(), "state": "accepted", "account_id": "u_rhyme", "created_at": "2023-11-14T22:13:20.000Z",
	}}, wire["items"])
	require.Equal(t, "2023-11-14T22:13:20.000Z", wire["created_at"])
	require.Equal(t, "2023-11-14T22:21:40.000Z", wire["updated_at"])

	// A list with no topic writes null, never an empty ShallowTag
	owner.RecommendsTopic = ""
	encoded, err = json.Marshal(buildCollectionEntity(starterPackTestHost, &owner, nil, nil))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(encoded, &wire))
	require.Contains(t, wire, "tag")
	require.Nil(t, wire["tag"])
	require.Equal(t, []any{}, wire["items"])
}

// TestFederatedItems keeps only the rows anyone may see whose account consented, as the FeaturedCollection does
func TestFederatedItems(t *testing.T) {

	authorized := model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "a", FeatureState: model.FeatureStateAuthorized, FeatureAuthorization: "https://remote.example/stamps/1"}}
	pending := model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "b", FeatureState: model.FeatureStatePending}}
	never := model.RecommendationItem{Recommendation: model.Recommendation{ActorID: "c"}}
	hidden := authorized
	hidden.ActorID = "d"
	hidden.IsOptedOut = true

	result := federatedItems([]model.RecommendationItem{authorized, pending, never, hidden})
	require.Len(t, result, 1)
	require.Equal(t, "a", result[0].ActorID)
}

// TestAuthorizeOptional lets a request with no token through as anonymous, and refuses a malformed one
func TestAuthorizeOptional(t *testing.T) {

	request := httptest.NewRequest(http.MethodGet, "/api/v1/collections/abc", nil)
	auth, err := authorizeOptional(nil, request, hasCollectionsScope)
	require.NoError(t, err)
	require.True(t, auth.UserID.IsZero())

	request.Header.Set("Authorization", "Basic abc")
	_, err = authorizeOptional(nil, request, hasCollectionsScope)
	require.Error(t, err)

	require.True(t, hasCollectionsScope([]string{"read:collections"}))
	require.False(t, hasCollectionsScope([]string{"read:accounts"}))
}
