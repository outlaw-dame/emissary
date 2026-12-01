package service

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
)

// fakeFetcher answers each URL with canned JSON, in the shapes the real sources returned on 2026-12-01, and
// records every URL asked for
type fakeFetcher struct {
	answers   map[string]string
	requested []string
}

func (fetcher *fakeFetcher) GetJSON(rawURL string, _ int64, result any) error {

	fetcher.requested = append(fetcher.requested, rawURL)

	answer, exists := fetcher.answers[rawURL]

	if !exists {
		return derp.NotFound("fakeFetcher", "No answer", rawURL)
	}

	return json.Unmarshal([]byte(answer), result)
}

func (fetcher *fakeFetcher) GetText(rawURL string, _ int64) (string, error) {

	fetcher.requested = append(fetcher.requested, rawURL)

	answer, exists := fetcher.answers[rawURL]

	if !exists {
		return "", derp.NotFound("fakeFetcher", "No answer", rawURL)
	}

	return answer, nil
}

func refs(candidates []discoveryCandidate) []string {
	result := make([]string, 0, len(candidates))
	for _, candidate := range candidates {
		result = append(result, candidate.ActorRef)
	}
	return result
}

func TestDiscover_FediDB(t *testing.T) {

	fetcher := &fakeFetcher{answers: map[string]string{
		discoveryFediDBURL: `{"data":[
			{"rank":1,"username":"Mastodon","domain":"mastodon.social","webfinger":"@Mastodon@mastodon.social","bio":"Official account"},
			{"rank":2,"username":"poet","domain":"example.social","bio":"Poems. #NoAI"},
			{"rank":3,"username":"bad@other.example","domain":"example.social"},
			{"rank":4,"username":"Writer","domain":"Writers.Example","name":"A writer"}
		]}`,
	}}

	result := discoverFediDB(fetcher)

	require.Equal(t, []string{"@Mastodon@mastodon.social", "@Writer@writers.example"}, refs(result))
	require.Equal(t, 1, result[0].Rank)
	require.Equal(t, 4, result[1].Rank)
}

func TestDiscover_MastodonDirectory(t *testing.T) {

	page := func(offset int) string {
		return "https://dir.example/api/v1/directory?limit=80&local=true&offset=" + strconv.Itoa(offset) + "&order=active"
	}

	fetcher := &fakeFetcher{answers: map[string]string{
		page(0): `[
			{"uri":"https://dir.example/users/ok","username":"ok","discoverable":true,"indexable":true,"noindex":false,"feature_approval":{"automatic":["public"]}},
			{"uri":"https://dir.example/users/old","username":"old"},
			{"uri":"https://dir.example/users/a","username":"a","indexable":false},
			{"uri":"https://dir.example/users/b","username":"b","discoverable":false},
			{"uri":"https://dir.example/users/c","username":"c","noindex":true},
			{"uri":"https://dir.example/users/d","username":"d","bot":true},
			{"uri":"https://dir.example/users/e","username":"e","feature_approval":{"automatic":["followers"],"manual":["public"]}},
			{"uri":"https://dir.example/users/f","username":"f","note":"<p>No bots please #NoBot</p>"},
			{"uri":"https://dir.example/users/g","username":"g","fields":[{"name":"AI","value":"#NoLLMs"}]},
			{"uri":"https://elsewhere.example/users/h","username":"h"}
		]`,
	}}

	result := discoverMastodonDirectory(fetcher, "dir.example")

	require.Equal(t, []string{
		"https://dir.example/users/ok",
		"https://dir.example/users/old", // An older server sends none of the flags, which refuses nothing
		"@h@dir.example",                // An id on another server is looked up by handle on this one
	}, refs(result))
	require.Equal(t, []int{1, 2, 10}, []int{result[0].Rank, result[1].Rank, result[2].Rank})

	// A short page is the last one
	require.Len(t, fetcher.requested, 1)

	// A host that is not a bare hostname is never asked
	require.Empty(t, discoverMastodonDirectory(fetcher, "dir.example/evil?x="))
}

func TestDiscover_PeerTube(t *testing.T) {

	index := discoveryPeerTubeIndexURL + "?count=20&healthy=true&sort=-totalLocalVideos&start=0"
	videos := func(host string) string {
		return "https://" + host + "/api/v1/videos?count=50&isLocal=true&nsfw=false&sort=-views&start=0"
	}

	many := make([]string, 0)
	for index := range discoveryMaxPerInstance + 5 {
		name := "c" + strconv.Itoa(index)
		many = append(many, `{"isLocal":true,"channel":{"url":"https://big.example/video-channels/`+name+`","name":"`+name+`","host":"big.example"}}`)
	}

	fetcher := &fakeFetcher{answers: map[string]string{
		index: `{"total":3,"data":[{"host":"tube.example","isNSFW":false},{"host":"nsfw.example","isNSFW":true},{"host":"big.example","isNSFW":false}]}`,
		videos("tube.example"): `{"data":[
			{"isLocal":true,"channel":{"url":"https://tube.example/video-channels/maker","name":"maker","host":"tube.example","displayName":"Maker"}},
			{"isLocal":true,"channel":{"url":"https://tube.example/video-channels/maker","name":"maker","host":"tube.example","displayName":"Maker"}},
			{"isLocal":false,"channel":{"url":"https://other.example/video-channels/x","name":"x","host":"other.example"}},
			{"isLocal":true,"nsfw":true,"channel":{"url":"https://tube.example/video-channels/n","name":"n","host":"tube.example"}},
			{"isLocal":true,"channel":{"url":"https://tube.example/video-channels/quiet","name":"quiet","host":"tube.example","displayName":"Quiet #NoIndex"}},
			{"isLocal":true,"channel":{"url":"https://cdn.example/video-channels/moved","name":"moved","host":"tube.example"}}
		]}`,
		videos("big.example"): `{"data":[` + strings.Join(many, ",") + `]}`,
	}}

	result := refs(discoverPeerTube(fetcher))

	require.Equal(t, []string{"https://tube.example/video-channels/maker", "@moved@tube.example"}, result[:2])
	require.Len(t, result, 2+discoveryMaxPerInstance, "each instance contributes at most its share")
	require.NotContains(t, fetcher.requested, videos("nsfw.example"))
}

func TestDiscover_Owncast(t *testing.T) {

	nodeInfo := func(host string) string { return "https://" + host + "/.well-known/nodeinfo" }
	links := func(href string) string {
		return `{"links":[{"rel":"http://nodeinfo.diaspora.software/ns/schema/2.0","href":"` + href + `"}]}`
	}

	fetcher := &fakeFetcher{answers: map[string]string{
		discoveryOwncastIndexURL: `{"sections":[
			{"name":"Live","instances":[
				{"url":"https://new.example","name":"New"},
				{"url":"https://old.example","name":"Old"},
				{"url":"https://nsfw.example","nsfw":true},
				{"url":"https://quiet.example","name":"Quiet","tags":[{"name":"noai"}]}
			]},
			{"name":"More","instances":[
				{"url":"https://old.example","name":"Old again"},
				{"url":"https://off.example","name":"Federation off"},
				{"url":"https://other.example","name":"Not Owncast"},
				{"url":"https://sneaky.example","name":"Points elsewhere"},
				{"url":"http://plain.example","name":"No https"}
			]}
		]}`,
		nodeInfo("new.example"):              links("https://new.example/nodeinfo/2.0"),
		"https://new.example/nodeinfo/2.0":   `{"software":{"name":"owncast"},"metadata":{"federation":{"username":"studio"}}}`,
		nodeInfo("old.example"):              links("https://old.example/nodeinfo/2.0"),
		"https://old.example/nodeinfo/2.0":   `{"software":{"name":"owncast"},"metadata":{"chat_enabled":true}}`,
		nodeInfo("other.example"):            links("https://other.example/nodeinfo/2.0"),
		"https://other.example/nodeinfo/2.0": `{"software":{"name":"mastodon"}}`,
		nodeInfo("sneaky.example"):           links("https://evil.example/nodeinfo/2.0"),
		// off.example answers 405 while federation is off, which the fake reports as an error
	}}

	require.Equal(t, []string{"@studio@new.example", "@streamer@old.example"}, refs(discoverOwncast(fetcher)))
	require.NotContains(t, fetcher.requested, "https://evil.example/nodeinfo/2.0")
	require.NotContains(t, fetcher.requested, nodeInfo("nsfw.example"))
	require.NotContains(t, fetcher.requested, nodeInfo("quiet.example"))
}

func TestDiscover_WriteFreely(t *testing.T) {

	reader := func(host string, skip int) string {
		return "https://" + host + "/read/api/posts?skip=" + strconv.Itoa(skip)
	}

	fetcher := &fakeFetcher{answers: map[string]string{
		discoveryWriteFreelyIndex: `{
			"Community.Example":{"uri":"Community.Example","secure":true,"reader":true,"open_registrations":false,"blogs":100,"posts":900},
			"open.example":{"uri":"open.example","secure":true,"reader":true,"open_registrations":true,"blogs":100,"posts":900},
			"spam.example":{"uri":"spam.example","secure":true,"reader":true,"open_registrations":false,"blogs":1000,"posts":1001},
			"noreader.example":{"uri":"noreader.example","secure":true,"reader":false,"open_registrations":false,"blogs":10,"posts":90},
			"insecure.example":{"uri":"insecure.example","secure":false,"reader":true,"open_registrations":false,"blogs":10,"posts":90}
		}`,
		reader("community.example", 0): `{"code":200,"data":[
			{"collection":{"alias":"poet","title":"Poems","public":true}},
			{"collection":{"alias":"poet","title":"Poems","public":true}},
			{"collection":{"alias":"secret","public":false}},
			{"collection":{"alias":"quiet","title":"Quiet #NoCrawl","public":true}},
			{"collection":{"alias":"../admin","public":true}},
			{}
		]}`,
	}}

	require.Equal(t, []string{"https://community.example/api/collections/poet"}, refs(discoverWriteFreely(fetcher)))

	for _, host := range []string{"open.example", "spam.example", "noreader.example", "insecure.example"} {
		require.NotContains(t, fetcher.requested, reader(host, 0), host)
	}
}

func TestDiscover_Castopod(t *testing.T) {

	fetcher := &fakeFetcher{answers: map[string]string{
		// popularityScore arrives as a number or a string, and one bad value must not lose the index
		discoveryCastopodIndexURL: `[
			{"link":"https://pod.example/@low","title":"Low","popularityScore":2,"dead":0,"explicit":0},
			{"link":"https://pod.example/@high","title":"High","popularityScore":"9","dead":0,"explicit":0},
			{"link":"https://pod.example/@dead","popularityScore":10,"dead":1,"explicit":0},
			{"link":"https://pod.example/@explicit","popularityScore":10,"dead":0,"explicit":1},
			{"link":"https://pod.example/@quiet","title":"Quiet","description":"#NoBot","popularityScore":8,"dead":0,"explicit":0},
			{"link":"https://pod.example/feed.xml","popularityScore":7,"dead":0,"explicit":0},
			{"link":"http://pod.example/@plain","popularityScore":6,"dead":0,"explicit":0},
			{"link":"https://pod.example/@odd","popularityScore":"n/a","dead":0,"explicit":0}
		]`,
	}}

	result := discoverCastopod(fetcher)

	require.Equal(t, []string{"@high@pod.example", "@low@pod.example", "@odd@pod.example"}, refs(result))
	require.Equal(t, []int{1, 2, 3}, []int{result[0].Rank, result[1].Rank, result[2].Rank})
}

func TestDiscover_Microblog(t *testing.T) {

	fetcher := &fakeFetcher{answers: map[string]string{
		discoveryMicroblogDiscovery: `{"items":[
			{"author":{"name":"Kyle","url":"https://kyle.example","_microblog":{"username":"kyle"}}},
			{"author":{"name":"Plain","url":"http://plain.example","_microblog":{"username":"plain"}}},
			{"author":{"name":"Hosted","url":"https://hosted.micro.blog/","_microblog":{"username":"Hosted"}}},
			{"author":{"name":"Quiet #NoSearch","url":"https://quiet.example","_microblog":{"username":"quiet"}}},
			{"author":{"name":"Nobody","url":"","_microblog":{"username":"nobody"}}}
		]}`,
	}}

	require.Equal(t, []string{"@kyle@kyle.example", "@plain@plain.example", "@Hosted@hosted.micro.blog"}, refs(discoverMicroblog(fetcher)))
}

func TestDiscover_SourceGroupsAndLimits(t *testing.T) {

	// Each Mastodon directory is its own source entry
	fetcher := &fakeFetcher{answers: map[string]string{
		"https://a.example/api/v1/directory?limit=80&local=true&offset=0&order=active": `[{"uri":"https://a.example/users/x","username":"x"}]`,
		"https://b.example/api/v1/directory?limit=80&local=true&offset=0&order=active": `[]`,
	}}

	groups := discoverSource(fetcher, model.DiscoverySourceDirectory, []string{"a.example", "b.example"})

	require.Equal(t, map[model.RemoteProfileSource][]discoveryCandidate{
		{Name: "directory:a.example", Reason: DiscoveryReasonDirectory}: {{ActorRef: "https://a.example/users/x", Rank: 1}},
	}, groups)

	// An unknown source does nothing
	require.Empty(t, discoverSource(fetcher, "unknown", nil))

	// One source queues each account once, and at most discoveryMaxCandidates
	candidates := make([]discoveryCandidate, 0)
	for index := range discoveryMaxCandidates + 10 {
		candidates = append(candidates, discoveryCandidate{ActorRef: "@u" + strconv.Itoa(index) + "@example.com"})
	}
	candidates = append([]discoveryCandidate{{ActorRef: "@U0@Example.com"}, {ActorRef: ""}}, candidates...)

	unique := uniqueCandidates(candidates)
	require.Len(t, unique, discoveryMaxCandidates)
	require.Equal(t, "@U0@Example.com", unique[0].ActorRef)
	require.Equal(t, "@u1@example.com", unique[1].ActorRef)
}

func TestDiscover_Handle(t *testing.T) {

	require.Equal(t, "@writer@example.com", handle("@writer", " Example.COM "))
	require.Equal(t, "@a.b-c_d@example.com", handle("a.b-c_d", "example.com"))

	for _, bad := range [][2]string{
		{"", "example.com"},
		{"writer", ""},
		{"writer", "localhost"},
		{"a@b", "example.com"},
		{"a/b", "example.com"},
		{"writer", "example.com:8080"},
		{"writer", "example.com/path"},
		{"writer", ".example.com"},
		{"writer", "10.0.0.1"},
		{"writer", "169.254.169.254"},
		{"writer", "127.1"},
		{"writer", "a..example.com"},
		{"writer", "-a.example.com"},
		{"writer", "a-.example.com"},
		{"writer", "::1"},
	} {
		require.Empty(t, handle(bad[0], bad[1]), bad)
	}

	require.Equal(t, "example.com", httpsHostname("https://Example.com/@pod", false))
	require.Empty(t, httpsHostname("http://example.com/", false))
	require.Equal(t, "example.com", httpsHostname("http://example.com/", true))
	require.Empty(t, httpsHostname("https://user@example.com/", false))
	require.Empty(t, httpsHostname("https://example.com:8443/", false))
	require.Empty(t, httpsHostname("javascript:alert(1)", true))
}

func TestDiscoveryHTTP_RefusesPlainHTTP(t *testing.T) {

	client := newDiscoveryHTTP(context.Background(), "test", false)
	result := map[string]any{}

	err := client.GetJSON("http://example.com/data.json", discoveryMaxResponse, &result)
	require.Error(t, err)
	require.Empty(t, client.robots, "a refused URL never reaches robots.txt")
}

// TestDiscover_CandidateKey ignores case where servers do (a handle, a URL's scheme and host), and keeps it
// where they do not (a URL's path)
func TestDiscover_CandidateKey(t *testing.T) {

	unique := uniqueCandidates([]discoveryCandidate{
		{ActorRef: "https://Example.com/users/Alice"},
		{ActorRef: "HTTPS://example.COM/users/Alice"},
		{ActorRef: "https://example.com/users/alice"},
		{ActorRef: "@Bob@Example.com"},
		{ActorRef: "@bob@example.com"},
	})

	require.Equal(t, []string{"https://Example.com/users/Alice", "https://example.com/users/alice", "@Bob@Example.com"}, refs(unique))
}

// TestDiscover_ParseRobots reads nothing from a host whose robots.txt could not be read whole, and otherwise
// follows RFC 9309
func TestDiscover_ParseRobots(t *testing.T) {

	failed := errors.New("failed")

	require.Nil(t, parseRobots(0, failed, ""), "no answer")
	require.Nil(t, parseRobots(200, failed, ""), "a success that could not be read whole (too large, or cut off)")

	require.True(t, parseRobots(404, failed, "").TestAgent("/api/v1/directory", discoveryRobotsAgent), "missing allows everything")
	require.False(t, parseRobots(503, failed, "").TestAgent("/", discoveryRobotsAgent), "a server error disallows everything")

	robots := parseRobots(200, nil, "User-agent: *\nDisallow: /api\n\nUser-agent: Emissary\nDisallow: /private\n")
	require.NotNil(t, robots)
	require.True(t, robots.TestAgent("/api/v1/directory", discoveryRobotsAgent), "the group naming Emissary replaces the * group")
	require.False(t, robots.TestAgent("/private/x", discoveryRobotsAgent))
	require.False(t, parseRobots(200, nil, "User-agent: *\nDisallow: /api\n").TestAgent("/api/config", discoveryRobotsAgent))
}

// TestDiscoveryHTTP_RunDeadline fails every request once the run's deadline has passed, without reaching
// the network
func TestDiscoveryHTTP_RunDeadline(t *testing.T) {

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	client := newDiscoveryHTTP(ctx, "test", false)
	result := map[string]any{}

	require.Error(t, client.GetJSON("https://example.com/data.json", discoveryMaxResponse, &result))
	require.Empty(t, client.robots, "robots.txt was not asked for either")
}

// TestDiscover_Inkwell reads writers from inkwell.social's sitemap: a one-part path that also begins entry
// paths, with at least two entries, the newest changed within the activity window
func TestDiscover_Inkwell(t *testing.T) {

	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	date := func(age time.Duration) string { return now.Add(-age).Format(time.RFC3339) }
	day := 24 * time.Hour

	location := func(path string, age time.Duration) string {
		return "<url><loc>https://inkwell.social" + path + "</loc><lastmod>" + date(age) + "</lastmod></url>"
	}

	sitemap := `<?xml version="1.0" encoding="UTF-8"?><urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` +
		location("", 0) + location("/explore", 0) + location("/switch", 0) + location("/switch/medium", 1*day) + location("/switch/substack", 2*day) +
		location("/older", 30*day) + location("/older/a", 20*day) + location("/older/b", 30*day) +
		location("/newer", 3*day) + location("/newer/a", 1*day) + location("/newer/b", 9*day) +
		location("/single", 1*day) + location("/single/a", 1*day) +
		location("/quiet", 1*day) + location("/quiet/a", 50*day) + location("/quiet/b", 60*day) +
		location("/future", 1*day) + location("/future/a", -30*day) + location("/future/b", 60*day) +
		location("/orphan/a", 1*day) + location("/orphan/b", 2*day) +
		location("/tag/poetry", 0) +
		`<url><loc>https://elsewhere.example/stray</loc></url><url><loc>https://elsewhere.example/stray/a</loc></url><url><loc>https://elsewhere.example/stray/b</loc></url>` +
		`</urlset>`

	fetcher := &fakeFetcher{answers: map[string]string{discoveryInkwellSitemap: sitemap}}

	result := discoverInkwell(fetcher, now)

	require.Equal(t, []string{"@newer@inkwell.social", "@older@inkwell.social"}, refs(result))
	require.Equal(t, []int{1, 2}, []int{result[0].Rank, result[1].Rank})

	// Not XML, or not there: nothing
	require.Empty(t, discoverInkwell(&fakeFetcher{answers: map[string]string{discoveryInkwellSitemap: "{}"}}, now))
	require.Empty(t, discoverInkwell(&fakeFetcher{}, now))
}
