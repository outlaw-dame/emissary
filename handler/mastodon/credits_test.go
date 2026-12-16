package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func creditsRequest(t *testing.T, method string, domain model.Domain) *httptest.ResponseRecorder {

	t.Helper()

	e := echo.New()
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(method, "/api/v1/emissary/credits", nil), recorder)

	require.NoError(t, answerCredits(ctx, &domain))
	return recorder
}

func domainWithSources(value string) model.Domain {
	domain := model.Domain{}
	if value != "" {
		domain.Data = mapof.String{model.DomainDataDiscoverySources: value}
	}
	return domain
}

func decodeCredits(t *testing.T, recorder *httptest.ResponseRecorder) []creditEntity {
	t.Helper()
	require.Equal(t, http.StatusOK, recorder.Code)
	var result []creditEntity
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &result))
	return result
}

// creditIDs returns the IDs of the credits, in order
func creditIDs(list []creditEntity) []string {

	result := make([]string, len(list))

	for index, credit := range list {
		result[index] = credit.ID
	}

	return result
}

// TestCredits_FediDBListedWhenEnabled lists FediDB with its license, both by default and when named
func TestCredits_FediDBListedWhenEnabled(t *testing.T) {

	for _, sources := range []string{"", "fedidb", "directory, fedidb", "fedidb, fedidevs"} {

		list := decodeCredits(t, creditsRequest(t, http.MethodGet, domainWithSources(sources)))

		require.Equal(t, creditEntity{
			ID:         "fedidb",
			Name:       "FediDB",
			URL:        "https://fedidb.org",
			License:    "CC BY 4.0",
			LicenseURL: "https://creativecommons.org/licenses/by/4.0/",
			Note:       list[0].Note,
		}, list[0], sources)
		require.NotEmpty(t, list[0].Note)
	}
}

// TestCredits_FediDevsListedWhenEnabled lists fedidevs.com by default and when the Domain names it, and says
// plainly that its data has no stated license
func TestCredits_FediDevsListedWhenEnabled(t *testing.T) {

	for sources, want := range map[string][]string{
		"":                   {"fedidb", "fedidevs"},
		"fedidevs":           {"fedidevs"},
		"directory,fedidevs": {"fedidevs"},
		"fedidb, fedidevs":   {"fedidb", "fedidevs"},
		" FediDevs ":         {"fedidevs"},
	} {
		list := decodeCredits(t, creditsRequest(t, http.MethodGet, domainWithSources(sources)))
		require.Equal(t, want, creditIDs(list), sources)

		credit := list[len(list)-1]
		require.Equal(t, "fedidevs", credit.ID)
		require.Equal(t, "fedidevs.com", credit.Name)
		require.Equal(t, "https://fedidevs.com", credit.URL)
		require.Empty(t, credit.License, "no license is stated for its data, and none is invented")
		require.Empty(t, credit.LicenseURL)
		require.Equal(t, "Starter packs from fedidevs.com help decide which accounts this server suggests. Its site states no license for its data.", credit.Note)
	}
}

// TestCredits_FediDevsOmittedWhenDisabled leaves fedidevs.com out when the Domain names other sources or none
func TestCredits_FediDevsOmittedWhenDisabled(t *testing.T) {

	for _, sources := range []string{"fedidb", "directory", "none", "directory, fedidb"} {
		list := decodeCredits(t, creditsRequest(t, http.MethodGet, domainWithSources(sources)))
		require.NotContains(t, creditIDs(list), "fedidevs", sources)
	}
}

// TestCredits_FediDBOmittedWhenDisabled leaves FediDB out when the Domain reads other sources or none, and
// answers [] rather than null
func TestCredits_FediDBOmittedWhenDisabled(t *testing.T) {

	for _, sources := range []string{"directory", "none"} {

		recorder := creditsRequest(t, http.MethodGet, domainWithSources(sources))

		require.Equal(t, http.StatusOK, recorder.Code)
		require.JSONEq(t, "[]", recorder.Body.String(), sources)
	}
}

// TestCredits_CacheableAndPublic sets a public cache header and CORS, and answers HEAD the same way
func TestCredits_CacheableAndPublic(t *testing.T) {

	for _, method := range []string{http.MethodGet, http.MethodHead} {

		recorder := creditsRequest(t, method, domainWithSources(""))

		require.Equal(t, http.StatusOK, recorder.Code)
		require.Equal(t, "public, max-age=3600", recorder.Header().Get("Cache-Control"))
		require.Equal(t, "*", recorder.Header().Get("Access-Control-Allow-Origin"))
		require.Equal(t, []string{"Host, X-Forwarded-Host"}, recorder.Header().Values("Vary"), "the answer depends on the Domain, which comes from the host")
	}
}

// A Vary header that another layer already set is kept
func TestCredits_VaryKeepsOtherValues(t *testing.T) {

	e := echo.New()
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(httptest.NewRequest(http.MethodGet, "/api/v1/emissary/credits", nil), recorder)
	ctx.Response().Header().Add("Vary", "Accept-Encoding")

	require.NoError(t, answerCredits(ctx, &model.Domain{}))
	require.Equal(t, []string{"Accept-Encoding", "Host, X-Forwarded-Host"}, recorder.Header().Values("Vary"))
}

// TestCredits_NoCreditTextInSuggestions sends a suggestion that FediDB ranked, with every signal set, and
// finds no credit wording anywhere in its JSON.  The credit lives on the credits endpoint.
func TestCredits_NoCreditTextInSuggestions(t *testing.T) {

	candidate := model.SuggestionCandidate{
		ActorID:         "https://remote.example/users/a",
		Sources:         []string{model.SuggestionSourceMostFollowed},
		PopularRank:     1,
		DirectoryCount:  2,
		FeaturedInCount: 1,
		OptedIn:         true,
	}

	accounts := map[string]object.Account{candidate.ActorID: {ID: "a"}}
	body, err := json.Marshal(buildSuggestions([]model.SuggestionCandidate{candidate}, accounts, nil, 10))

	require.NoError(t, err)
	require.Contains(t, string(body), "most_followed")
	require.NotContains(t, strings.ToLower(string(body)), "fedidb")
	require.NotContains(t, strings.ToLower(string(body)), "via ")
	require.NotContains(t, strings.ToLower(string(body)), "cc by")
}
