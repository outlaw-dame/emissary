package service

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// fediDevsListingFixture is the shape of https://fedidevs.com/starter-packs/ on 2026-12-03: each pack linked
// twice, among the site's other links, and the next page behind a query string robots.txt disallows
const fediDevsListingFixture = `<!DOCTYPE html><html lang="en"><head><title>Starter Packs</title></head><body>
<a href="/">Home</a> <a href="/faq/">FAQ</a> <a href="/?q=">Search</a>
<div><a href="/s/MTExNQ/" class="block">WebGL</a><a href="/s/MTExNQ/">WebGL &amp; Browser</a></div>
<div><a href="https://fedidevs.com/s/MTExNA/">Python</a></div>
<div><a href="https://evil.example/s/MTExMw/">elsewhere</a> <a href="/s/bad%20slug/">bad</a> <a href="/s/MTExMQ/?x=1">query</a></div>
<a href="/starter-packs/?page=2">Next</a>
</body></html>`

// fediDevsPackFixture is the shape of a pack page (https://fedidevs.com/s/MTExNQ/) on 2026-12-03, trimmed
const fediDevsPackFixture = `<!DOCTYPE html><html lang="en"><head>
<title>WebGL &amp; Browser Indie Game Developers - Mastodon Starter Pack</title>
<meta name="description" content="Indie developers building free browser games — curated by Ant Games.">
<meta property="og:title" content="WebGL &amp; Browser Indie Game Developers - Mastodon Starter Pack">
<meta property="og:description" content="ignored, the description meta comes first">
</head><body>
<a href="https://fosstodon.org/@fedidevs">fedidevs on Mastodon</a>
<div id="pack-account-card-3867152" class="p-3">
  <img src="https://cdn.example/header.png" alt="Header Image">
  <h5>aeva</h5>
  <a href="https://mastodon.gamedev.place/@aeva" target="_blank">@<span class="__cf_email__">[email&#160;protected]</span></a>
  <div class="prose"><p>A bio with a <a href="https://example.com/@notamember">link</a>.</p></div>
</div>
<div id="pack-account-card-2">
  <a href="https://bad.example/@who?ref=1">a link with a query</a>
  <a href="https://mastodon.social/@mrdoob" target="_blank">@mrdoob</a>
</div>
<div id="pack-account-card-3"><a href="https://mastodon.social/@mrdoob">the same account again</a></div>
<div id="pack-account-card-4"><a href="https://mastodon.social/users/nobody">not a profile link</a></div>
</body></html>`

// TestFediDevs_ParseListing keeps each pack page once, in order, on fedidevs.com only, and never a query string
func TestFediDevs_ParseListing(t *testing.T) {

	require.Equal(t, []string{
		"https://fedidevs.com/s/MTExNQ/",
		"https://fedidevs.com/s/MTExNA/",
	}, parseFediDevsListing(fediDevsListingFixture))

	require.Empty(t, parseFediDevsListing("<html><a href='/faq/'>FAQ</a>"))
	require.Empty(t, parseFediDevsListing("not html at all <<<"))

	// At most discoveryFediDevsMaxPacks
	many := strings.Builder{}
	for index := range 50 {
		many.WriteString(`<a href="/s/P` + string(rune('A'+index%26)) + string(rune('a'+index/26)) + `/">x</a>`)
	}
	require.Len(t, parseFediDevsListing(many.String()), discoveryFediDevsMaxPacks)
}

// TestFediDevs_ParsePack reads the name, description, and each card's profile link as a handle, once each
func TestFediDevs_ParsePack(t *testing.T) {

	pack, ok := parseFediDevsPack(fediDevsPackFixture)
	require.True(t, ok)
	require.Equal(t, "WebGL & Browser Indie Game Developers", pack.Name)
	require.Equal(t, "Indie developers building free browser games — curated by Ant Games.", pack.Description)
	require.Equal(t, []string{"@aeva@mastodon.gamedev.place", "@mrdoob@mastodon.social"}, pack.Members)

	// fedidevs.com sets no topic, so its name and description decide
	require.Equal(t, []string{"gamedev", "programming"}, pack.Topics)
	require.True(t, pack.TopicsDerived)

	// A pack whose text names no topic stores none
	pack, ok = parseFediDevsPack(`<title>Friends</title><div id="pack-account-card-1"><a href="https://mastodon.social/@someone">x</a></div>`)
	require.True(t, ok)
	require.Empty(t, pack.Topics)
	require.False(t, pack.TopicsDerived)
}

// TestFediDevs_BrokenMarkup returns nothing for a page it no longer understands, rather than something wrong
func TestFediDevs_BrokenMarkup(t *testing.T) {

	// No account cards: the markup changed
	_, ok := parseFediDevsPack(`<html><head><title>A Pack</title></head><body><a href="https://mastodon.social/@someone">x</a></body></html>`)
	require.False(t, ok, "a link outside any card is never a member")

	// No name
	_, ok = parseFediDevsPack(`<div id="pack-account-card-1"><a href="https://mastodon.social/@someone">x</a></div>`)
	require.False(t, ok)

	// Unclosed tags and a truncated page still yield what is there
	pack, ok := parseFediDevsPack(`<title>Cut off - Mastodon Starter Pack<div id="pack-account-card-1"><a href="https://mastodon.social/@someone"`)
	require.False(t, ok, "a link whose tag never closes is not read")
	require.Empty(t, pack.Members)

	pack, ok = parseFediDevsPack(`<title>Cut off</title><div id="pack-account-card-1"><p><a href="https://mastodon.social/@someone">x`)
	require.True(t, ok)
	require.Equal(t, []string{"@someone@mastodon.social"}, pack.Members)

	// At most RemotePackMaxMembers, and a long name is cut
	many := strings.Builder{}
	many.WriteString("<title>" + strings.Repeat("n", 300) + "</title>")
	for index := range 200 {
		many.WriteString(`<div id="pack-account-card-x"><a href="https://mastodon.social/@user` + strings.Repeat("a", index%5) + "b" + string(rune('a'+index%26)) + string(rune('a'+index/26)) + `">x</a></div>`)
	}
	pack, ok = parseFediDevsPack(many.String())
	require.True(t, ok)
	require.Len(t, pack.Members, model.RemotePackMaxMembers)
	require.Len(t, []rune(pack.Name), model.RemotePackMaxNameLength)
}

// TestFediDevs_MemberHandle accepts only https://{host}/@{username}
func TestFediDevs_MemberHandle(t *testing.T) {
	require.Equal(t, "@aeva@mastodon.gamedev.place", fediDevsMemberHandle("https://mastodon.gamedev.place/@aeva"))
	require.Equal(t, "@aeva@mastodon.gamedev.place", fediDevsMemberHandle("https://Mastodon.Gamedev.Place/@aeva/"))
	require.Equal(t, "", fediDevsMemberHandle("http://mastodon.social/@aeva"), "https only")
	require.Equal(t, "", fediDevsMemberHandle("https://mastodon.social/@aeva/123"), "a post, not a profile")
	require.Equal(t, "", fediDevsMemberHandle("https://mastodon.social/users/aeva"))
	require.Equal(t, "", fediDevsMemberHandle("https://mastodon.social/@aeva@other.example"), "another server's account")
	require.Equal(t, "", fediDevsMemberHandle("https://127.0.0.1/@aeva"), "never an IP address")
	require.Equal(t, "", fediDevsMemberHandle("https://mastodon.social:8443/@aeva"))
	require.Equal(t, "", fediDevsMemberHandle("javascript:alert(1)"))
}

// TestFediDevs_Discover reads the listing and each pack page, skips a page it cannot read or understand, and
// ranks the packs in the listing's order
func TestFediDevs_Discover(t *testing.T) {

	now := time.Unix(1_800_000_000, 0)

	fetcher := &fakeFetcher{answers: map[string]string{
		discoveryFediDevsListing:         fediDevsListingFixture,
		"https://fedidevs.com/s/MTExNA/": "<html><title>Python</title><p>no cards</p></html>",
		"https://fedidevs.com/s/MTExNQ/": fediDevsPackFixture,
	}}

	packs := discoverFediDevs(fetcher, now)
	require.Len(t, packs, 1)
	require.Equal(t, "https://fedidevs.com/s/MTExNQ/", packs[0].SourceURL)
	require.Equal(t, model.DiscoverySourceFediDevs, packs[0].Source)
	require.Equal(t, 1, packs[0].Rank)
	require.Equal(t, now.Unix(), packs[0].FetchedDate)

	// A listing that cannot be read reads nothing more
	fetcher = &fakeFetcher{answers: map[string]string{}}
	require.Empty(t, discoverFediDevs(fetcher, now))
	require.Equal(t, []string{discoveryFediDevsListing}, fetcher.requested)
}

// fediDevsServer answers as fedidevs.com would, over TLS, with the provided robots.txt and pages
func fediDevsServer(t *testing.T, robots string, pages map[string]string) (*discoveryHTTP, *[]string) {

	requested := make([]string, 0)
	var mutex sync.Mutex

	server := httptest.NewTLSServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {

		mutex.Lock()
		requested = append(requested, request.URL.RequestURI())
		mutex.Unlock()

		if request.URL.Path == "/robots.txt" {
			_, _ = writer.Write([]byte(robots))
			return
		}

		page, exists := pages[request.URL.RequestURI()]

		if !exists {
			http.NotFound(writer, request)
			return
		}

		writer.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = writer.Write([]byte(page))
	}))

	t.Cleanup(server.Close)

	serverURL, err := url.Parse(server.URL)
	require.NoError(t, err)

	base := server.Client().Transport

	client := newDiscoveryHTTP(context.Background(), "Emissary (test)", true)
	client.testTransport = roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		require.Equal(t, discoveryFediDevsHost, request.URL.Hostname(), "only fedidevs.com is asked")
		require.Equal(t, "Emissary (test)", request.Header.Get("User-Agent"))
		forward := request.Clone(request.Context())
		forward.URL.Host = serverURL.Host
		forward.Host = serverURL.Host
		return base.RoundTrip(forward)
	})

	return client, &requested
}

// fediDevsRobots is fedidevs.com's robots.txt on 2026-12-03
const fediDevsRobots = "User-agent: Googlebot\nAllow: /\n\nUser-agent: *\nDisallow: /*?\nDisallow: /csrf\n\nSitemap: https://fedidevs.com/sitemap.xml\n"

// TestFediDevs_OverHTTP reads only what fedidevs.com's robots.txt allows, through the real discovery client
func TestFediDevs_OverHTTP(t *testing.T) {

	now := time.Unix(1_800_000_000, 0)

	client, requested := fediDevsServer(t, fediDevsRobots, map[string]string{
		"/starter-packs/": fediDevsListingFixture,
		"/s/MTExNQ/":      fediDevsPackFixture,
		"/s/MTExNA/":      strings.Repeat("x", discoveryFediDevsMaxPage+1), // Larger than the cap
	})

	packs := discoverFediDevs(client, now)
	require.Len(t, packs, 1, "the page past the size cap is skipped")
	require.Equal(t, []string{"@aeva@mastodon.gamedev.place", "@mrdoob@mastodon.social"}, packs[0].Members)

	for _, path := range *requested {
		require.NotContains(t, path, "?", "robots.txt disallows every query string")
	}

	// robots.txt as fedidevs.com writes it allows the pages read, and refuses the next page of the listing
	_, err := client.GetText("https://fedidevs.com/starter-packs/?page=2", discoveryFediDevsMaxPage)
	require.Error(t, err)
}

// TestFediDevs_RobotsRefuse reads nothing from a host whose robots.txt refuses Emissary
func TestFediDevs_RobotsRefuse(t *testing.T) {

	client, requested := fediDevsServer(t, "User-agent: *\nDisallow: /\n", map[string]string{
		"/starter-packs/": fediDevsListingFixture,
		"/s/MTExNQ/":      fediDevsPackFixture,
	})

	require.Empty(t, discoverFediDevs(client, time.Now()))
	require.Equal(t, []string{"/robots.txt"}, *requested)
}

// TestFediDevs_QueueIsBounded keeps a run's member reads to discoveryPacksMaxQueued: 30 packs of
// RemotePackMaxMembers fit, each member is planned once under the first pack that names it, and a member whose
// profile was read lately is not planned at all
func TestFediDevs_QueueIsBounded(t *testing.T) {

	require.LessOrEqual(t, discoveryFediDevsMaxPacks*model.RemotePackMaxMembers, discoveryPacksMaxQueued, "a full run fits the bound")

	packs := make([]model.RemotePack, 0, discoveryFediDevsMaxPacks)

	for packIndex := range discoveryFediDevsMaxPacks {
		pack := model.NewRemotePack()
		pack.Source = model.DiscoverySourceFediDevs
		pack.Rank = packIndex + 1
		for memberIndex := range 200 { // more than any parsed pack holds
			pack.Members = append(pack.Members, "@user"+strconv.Itoa(packIndex*1000+memberIndex)+"@example.social")
		}
		packs = append(packs, pack)
	}

	// The first pack shares one member with the second, and one member was read lately
	packs[1].Members[0] = packs[0].Members[0]
	fresh := map[string]bool{packs[0].Members[1]: true}

	plans := planPackQueue(packs, fresh)
	require.Len(t, plans, discoveryFediDevsMaxPacks)

	total := 0
	seen := make(map[string]bool)

	for index, plan := range plans {
		require.Equal(t, index+1, plan.rank)
		require.Equal(t, model.DiscoverySourceFediDevs, plan.source)
		require.LessOrEqual(t, len(plan.members), model.RemotePackMaxMembers)

		for _, member := range plan.members {
			require.False(t, seen[member], "each member once")
			seen[member] = true
		}

		total += len(plan.members)
	}

	require.False(t, seen[packs[0].Members[1]], "a member read lately is not queued")
	require.Len(t, plans[1].members, model.RemotePackMaxMembers-1, "a member the first pack named is queued under it alone")
	require.LessOrEqual(t, total, discoveryPacksMaxQueued)

	// The packs' members, each once, for the freshness query
	require.Len(t, packMembers(packs[:2]), 399)
}
