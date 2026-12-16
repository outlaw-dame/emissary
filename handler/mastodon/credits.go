package mastodon

import (
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/benpate/derp"
	"github.com/labstack/echo/v4"
)

// creditsCacheControl lets a browser or a CDN keep the answer for an hour.  It names the data sources the
// administrator switched on, which changes rarely, and it holds nothing about any User.
const creditsCacheControl = "public, max-age=3600" // #nosec G101 -- this is an HTTP Cache-Control header value, not a credential

// creditsVary names the request headers that choose which Domain answers.  The Domain comes from the Host header,
// or from X-Forwarded-Host when the server is set to trust it, so a shared cache must keep one copy for each.
const creditsVary = "Host, X-Forwarded-Host" // #nosec G101 -- this is an HTTP Vary header value, not a credential

// creditEntity is one data source Emissary reads for this server, with the license its data comes under.
// Clients show these on a credits page in Settings, not beside suggestions or in feeds.
type creditEntity struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	URL        string `json:"url"`
	License    string `json:"license"`
	LicenseURL string `json:"license_url"`
	Note       string `json:"note"`
}

// creditsBySource holds the credit for each discovery source whose data needs one.  A source that is not
// listed here asks for no credit and is left out of the answer.
var creditsBySource = map[string]creditEntity{
	model.DiscoverySourceFediDB: {
		ID:         model.DiscoverySourceFediDB,
		Name:       "FediDB",
		URL:        "https://fedidb.org",
		License:    "CC BY 4.0",
		LicenseURL: "https://creativecommons.org/licenses/by/4.0/",
		Note:       "Popular accounts on the fediverse help decide which accounts this server suggests.",
	},
	model.DiscoverySourceFediDevs: {
		ID:   model.DiscoverySourceFediDevs,
		Name: "fedidevs.com",
		URL:  "https://fedidevs.com",
		// Its site states no license for its data (its code is MIT, which is not a license for the packs), so
		// none is named here.  A pack from it carries no credit of its own: this entry is the credit.
		Note: "Starter packs from fedidevs.com help decide which accounts this server suggests. Its site states no license for its data.",
	},
}

// buildCredits returns the credits for the discovery sources a Domain reads, in the order the sources are
// scheduled.  It is never nil, so the JSON is [] when there is nothing to credit.
func buildCredits(domain *model.Domain) []creditEntity {

	result := make([]creditEntity, 0, len(creditsBySource))

	for _, source := range domain.DiscoverySources() {
		if credit, ok := creditsBySource[source]; ok {
			result = append(result, credit)
		}
	}

	return result
}

// answerCredits writes the credits for a Domain with the public cache header.  Nothing here depends on who
// asks, so no token is needed.  The answer does depend on which Domain was asked, so it varies by host.
// The origin does not matter: the CORS header is the same "*" for every caller.
func answerCredits(ctx echo.Context, domain *model.Domain) error {
	setSuggestionsCORS(ctx)
	ctx.Response().Header().Set("Cache-Control", creditsCacheControl)
	ctx.Response().Header().Add("Vary", creditsVary)
	return ctx.JSON(http.StatusOK, buildCredits(domain))
}

// GetCredits answers Emissary's credits: the data sources this server uses and their licenses (not in
// Mastodon).  It is public, like the instance endpoints.
func GetCredits(serverFactory *server.Factory) echo.HandlerFunc {

	const location = "handler.mastodon.GetCredits"

	return func(ctx echo.Context) error {

		factory, err := serverFactory.ByHostname(serverFactory.Hostname(ctx.Request()))

		if err != nil {
			return derp.Wrap(err, location, "Unrecognized Domain")
		}

		return answerCredits(ctx, factory.Domain().Cached())
	}
}
