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

// TestCredits_FediDBListedWhenEnabled lists FediDB with its license, both by default and when named
func TestCredits_FediDBListedWhenEnabled(t *testing.T) {

	for _, sources := range []string{"", "fedidb", "directory, fedidb"} {

		list := decodeCredits(t, creditsRequest(t, http.MethodGet, domainWithSources(sources)))

		require.Len(t, list, 1, sources)
		require.Equal(t, creditEntity{
			ID:         "fedidb",
			Name:       "FediDB",
			URL:        "https://fedidb.org",
			License:    "CC BY 4.0",
			LicenseURL: "https://creativecommons.org/licenses/by/4.0/",
			Note:       list[0].Note,
		}, list[0])
		require.NotEmpty(t, list[0].Note)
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
