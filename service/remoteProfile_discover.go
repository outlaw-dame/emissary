package service

import (
	"cmp"
	"context"
	"encoding/json"
	"encoding/xml"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/remote"
	"github.com/rs/zerolog/log"
	"github.com/temoto/robotstxt"
)

// Discovery reads public directories for accounts that Qwerty might recommend, and queues each one for
// RefreshRemoteProfile.  A directory only ever suggests: the actor's own document decides whether the
// account may be recommended (see model.RemoteProfile.IsRecommendable).  A directory can still refuse an
// account, though: one it marks as unwilling, or whose listing carries an opt-out marker, is never queued,
// so not even its actor is read.
//
// Each source names its endpoint by the platform's own documentation or source code:
//
//   - fedidb:      https://api.fedidb.org/v1/popular-accounts (FediDB API docs; data CC BY 4.0, credit required)
//   - directory:   /api/v1/directory?local=true on Mastodon and Hometown (Api::V1::DirectoriesController),
//     which lists only accounts that chose to be in it (discoverable)
//   - peertube:    instances.joinpeertube.org's index, then the channels behind each instance's most viewed
//     local videos (/api/v1/videos).  PeerTube hard-codes discoverable and indexable (models/actor/actor.ts), so for its
//     accounts the opt-out markers are the only signal.
//   - owncast:     directory.owncast.online/api/home, which lists only servers whose admin opted in, then each
//     server's federated username, from its NodeInfo (Owncast's robots.txt disallows /api)
//   - writefreely: writefreely.org/instances.json, then the Reader (/read/api/posts) of instances that run one,
//     which lists posts from public blogs only
//   - castopod:    index.castopod.org/podcastindex.json, the Castopod podcast index
//   - microblog:   micro.blog/posts/discover (Micro.blog's documented JSON Feed); only blogs that turned on
//     ActivityPub answer WebFinger, so the others fail to load and are skipped
//
//   - inkwell:     inkwell.social's sitemap, which lists every writer with a public entry except those
//     Inkwell itself holds back as spam or has suspended (apps/api SitemapController).  Its robots.txt
//     disallows /api/ for every crawler, so /api/explore/writers is never read.
//
// Ghost, Plume, and Funkwhale publish no directory that may be read: Ghost's Explore is behind a bot
// challenge and robots.txt, Funkwhale requires sign-in by default, and Plume has none.  Their accounts reach Qwerty through FediDB and through the accounts people follow.
//
// Every request names this server in its User-Agent, honors the host's robots.txt, and reads a bounded
// answer; a host that refuses, fails, or answers something else contributes nothing.

// Why each source would recommend an account (model.RemoteProfileSource.Reason)
const (
	DiscoveryReasonPopular   = "popular"
	DiscoveryReasonDirectory = "directory"
	DiscoveryReasonVideo     = "video"
	DiscoveryReasonStreamer  = "streamer"
	DiscoveryReasonWriter    = "writer"
	DiscoveryReasonPodcaster = "podcaster"
	DiscoveryReasonBlogger   = "blogger"
)

// Bounds on what one run of one source reads and queues
const (
	discoveryRequestTimeout     = 20 * time.Second
	discoveryRunTimeout         = 5 * time.Minute // Well inside the queue's 8-minute lock, so no second server picks the task up
	discoveryMaxResponse        = 4 << 20         // Any single answer
	discoveryMaxIndexResponse   = 16 << 20        // The Castopod index, which lists every podcast at once
	discoveryMaxRobotsResponse  = 512 << 10
	discoveryMaxCandidates      = 200 // Accounts one source queues per run
	discoveryDirectoryPageSize  = 80  // Mastodon's own maximum (Api::BaseController)
	discoveryDirectoryPages     = 3
	discoveryPeerTubeInstances  = 10
	discoveryPeerTubeVideos     = 50
	discoveryMaxPerInstance     = 20 // So no one PeerTube or WriteFreely instance fills a source's share
	discoveryOwncastServers     = 25
	discoveryWriteFreelyHosts   = 10
	discoveryWriteFreelyPages   = 2 // The Reader answers ten posts a page
	discoveryCastopodPodcasts   = 100
	discoveryRobotsAgent        = "Emissary"
	discoveryFediDBURL          = "https://api.fedidb.org/v1/popular-accounts"
	discoveryPeerTubeIndexURL   = "https://instances.joinpeertube.org/api/v1/instances"
	discoveryOwncastIndexURL    = "https://directory.owncast.online/api/home"
	discoveryWriteFreelyIndex   = "https://writefreely.org/instances.json"
	discoveryCastopodIndexURL   = "https://index.castopod.org/podcastindex.json"
	discoveryMicroblogDiscovery = "https://micro.blog/posts/discover"
	discoveryInkwellSitemap     = "https://inkwell.social/sitemap.xml"
	discoveryInkwellHost        = "inkwell.social"
	discoveryInkwellWriters     = 100
	discoveryMaxSitemapResponse = 8 << 20
)

// discoveryCandidate is one account a source suggests: an actor URL or a WebFinger @user@host handle
type discoveryCandidate struct {
	ActorRef string
	Rank     int
}

// discoveryFetcher reads one JSON document.  The network implementation is discoveryHTTP; tests substitute
// canned answers.
type discoveryFetcher interface {
	GetJSON(rawURL string, maxSize int64, result any) error
	GetText(rawURL string, maxSize int64) (string, error)
}

// Discover runs one discovery source for this Domain and queues every account it suggests.  It returns how
// many accounts were queued.  It makes network requests, so the caller passes a plain session, never a
// transaction.
func (service *RemoteProfile) Discover(session data.Session, sourceName string) (int, error) {

	const location = "service.RemoteProfile.Discover"

	domain := service.domainService.Cached()

	// RULE: Only a source this Domain reads is run, so switching one off stops it at once
	if !slices.Contains(domain.DiscoverySources(), sourceName) {
		return 0, nil
	}

	// RULE: The whole run has a deadline, not only each request.  A listed host can answer slowly on purpose,
	// and a run that outlived the queue's lock would be claimed and run again by another server.
	ctx, cancel := context.WithTimeout(context.Background(), discoveryRunTimeout)
	defer cancel()

	fetcher := newDiscoveryHTTP(ctx, service.userAgent, service.activityService.AllowPrivateIPs())

	// A source that publishes starter packs stores its packs, and queues their members
	if sourceName == model.DiscoverySourceFediDevs {
		return service.discoverPacks(session, discoverFediDevs(fetcher, time.Now()), time.Now()), nil
	}

	count := 0

	for source, candidates := range discoverSource(fetcher, sourceName, domain.DiscoveryDirectoryHosts()) {

		for _, candidate := range candidates {
			source.Rank = candidate.Rank
			service.Queue(session, candidate.ActorRef, source)
			count++
		}
	}

	if count == 0 {
		log.Debug().Str("location", location).Str("source", sourceName).Msg("Discovery source suggested no accounts")
	}

	return count, nil
}

// discoverSource runs one source and returns its suggestions, grouped by the source entry each is recorded
// under (one per directory host, for the Mastodon directories).  Each group holds at most
// discoveryMaxCandidates accounts, each once.
func discoverSource(fetcher discoveryFetcher, sourceName string, directoryHosts []string) map[model.RemoteProfileSource][]discoveryCandidate {

	result := make(map[model.RemoteProfileSource][]discoveryCandidate)

	add := func(name string, reason string, candidates []discoveryCandidate) {
		if candidates = uniqueCandidates(candidates); len(candidates) > 0 {
			result[model.RemoteProfileSource{Name: name, Reason: reason}] = candidates
		}
	}

	switch sourceName {

	case model.DiscoverySourceFediDB:
		add(sourceName, DiscoveryReasonPopular, discoverFediDB(fetcher))

	case model.DiscoverySourceDirectory:
		for _, host := range directoryHosts {
			add(sourceName+":"+host, DiscoveryReasonDirectory, discoverMastodonDirectory(fetcher, host))
		}

	case model.DiscoverySourcePeerTube:
		add(sourceName, DiscoveryReasonVideo, discoverPeerTube(fetcher))

	case model.DiscoverySourceOwncast:
		add(sourceName, DiscoveryReasonStreamer, discoverOwncast(fetcher))

	case model.DiscoverySourceWriteFreely:
		add(sourceName, DiscoveryReasonWriter, discoverWriteFreely(fetcher))

	case model.DiscoverySourceCastopod:
		add(sourceName, DiscoveryReasonPodcaster, discoverCastopod(fetcher))

	case model.DiscoverySourceMicroblog:
		add(sourceName, DiscoveryReasonBlogger, discoverMicroblog(fetcher))

	case model.DiscoverySourceInkwell:
		add(sourceName, DiscoveryReasonWriter, discoverInkwell(fetcher, time.Now()))
	}

	return result
}

// uniqueCandidates keeps the first suggestion of each account, at most discoveryMaxCandidates of them
func uniqueCandidates(candidates []discoveryCandidate) []discoveryCandidate {

	result := make([]discoveryCandidate, 0, min(len(candidates), discoveryMaxCandidates))
	seen := make(map[string]bool, len(candidates))

	for _, candidate := range candidates {

		key := candidateKey(candidate.ActorRef)

		if (candidate.ActorRef == "") || seen[key] {
			continue
		}

		seen[key] = true
		result = append(result, candidate)

		if len(result) == discoveryMaxCandidates {
			break
		}
	}

	return result
}

// containsCandidate returns TRUE when the account is already among the candidates
func containsCandidate(candidates []discoveryCandidate, actorRef string) bool {
	key := candidateKey(actorRef)

	return slices.ContainsFunc(candidates, func(candidate discoveryCandidate) bool {
		return candidateKey(candidate.ActorRef) == key
	})
}

// candidateKey compares accounts the way their servers do: a WebFinger handle ignores case, but in a URL
// only the scheme and host do, so two actors whose paths differ only in case stay two
func candidateKey(actorRef string) string {

	if strings.HasPrefix(actorRef, "@") {
		return strings.ToLower(actorRef)
	}

	if parsed, err := url.Parse(actorRef); err == nil {
		parsed.Scheme = strings.ToLower(parsed.Scheme)
		parsed.Host = strings.ToLower(parsed.Host)
		return parsed.String()
	}

	return actorRef
}

// listingRefuses returns TRUE when a directory's own copy of an account carries an opt-out marker.  The
// actor is read again before anything is recommended; this only spares reading it at all.
func listingRefuses(texts ...string) bool {
	return len(model.OptOutMarkers(texts...)) > 0
}

// handle returns a WebFinger @user@host handle, or "" when either part is missing or malformed
func handle(username string, hostname string) string {

	username = strings.TrimPrefix(strings.TrimSpace(username), "@")
	hostname = strings.ToLower(strings.TrimSpace(hostname))

	if !isDiscoveryUsername(username) || !isDiscoveryHostname(hostname) {
		return ""
	}

	return "@" + username + "@" + hostname
}

// isDiscoveryUsername accepts the characters a WebFinger username may hold, and nothing that would change
// what is looked up (another "@", a path, or a query)
func isDiscoveryUsername(value string) bool {

	if (value == "") || (len(value) > 128) {
		return false
	}

	for _, r := range value {
		switch {
		case (r >= 'a') && (r <= 'z'), (r >= 'A') && (r <= 'Z'), (r >= '0') && (r <= '9'):
		case (r == '_') || (r == '-') || (r == '.'):
		default:
			return false
		}
	}

	return true
}

// isDiscoveryHostname accepts a bare lowercase DNS name of at least two labels: no scheme, port, path, user,
// or IP address, and no empty label or label that starts or ends with a hyphen
func isDiscoveryHostname(value string) bool {

	if (value == "") || (len(value) > 253) || (net.ParseIP(value) != nil) {
		return false
	}

	labels := strings.Split(value, ".")

	if len(labels) < 2 {
		return false
	}

	for _, label := range labels {

		if (label == "") || (len(label) > 63) || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}

		for _, r := range label {
			switch {
			case (r >= 'a') && (r <= 'z'), (r >= '0') && (r <= '9'), (r == '-'):
			default:
				return false
			}
		}
	}

	// A name whose last label is all digits is an IP address in another spelling (such as 127.1)
	last := labels[len(labels)-1]
	return strings.Trim(last, "0123456789") != ""
}

// httpsHostname returns the hostname of an https URL (any scheme when allowHTTP is TRUE), or "" for anything else
func httpsHostname(rawURL string, allowHTTP bool) string {

	parsed, err := url.Parse(strings.TrimSpace(rawURL))

	if (err != nil) || (parsed.User != nil) || (parsed.Port() != "") {
		return ""
	}

	switch {
	case parsed.Scheme == "https":
	case allowHTTP && (parsed.Scheme == "http"):
	default:
		return ""
	}

	if hostname := strings.ToLower(parsed.Hostname()); isDiscoveryHostname(hostname) {
		return hostname
	}

	return ""
}

/******************************************
 * FediDB
 ******************************************/

type fediDBPopularAccounts struct {
	Data []struct {
		Rank      int    `json:"rank"`
		Username  string `json:"username"`
		Domain    string `json:"domain"`
		Name      string `json:"name"`
		Bio       string `json:"bio"`
		Webfinger string `json:"webfinger"`
	} `json:"data"`
}

// discoverFediDB reads FediDB's popular accounts.  FediDB's terms ask for credit (CC BY 4.0), a descriptive
// User-Agent, and no profiling of people; Qwerty uses the list only to find accounts to read.
func discoverFediDB(fetcher discoveryFetcher) []discoveryCandidate {

	response := fediDBPopularAccounts{}

	if err := fetcher.GetJSON(discoveryFediDBURL, discoveryMaxResponse, &response); err != nil {
		return nil
	}

	result := make([]discoveryCandidate, 0, len(response.Data))

	for _, account := range response.Data {

		if listingRefuses(account.Name, account.Bio, account.Username) {
			continue
		}

		// The handle is rebuilt from its parts, so a malformed one is never looked up
		if actorRef := handle(account.Username, account.Domain); actorRef != "" {
			result = append(result, discoveryCandidate{ActorRef: actorRef, Rank: account.Rank})
		}
	}

	return result
}

/******************************************
 * Mastodon-compatible profile directories
 ******************************************/

type mastodonDirectoryAccount struct {
	URI          string `json:"uri"`
	Username     string `json:"username"`
	DisplayName  string `json:"display_name"`
	Note         string `json:"note"`
	Discoverable *bool  `json:"discoverable"`
	Indexable    *bool  `json:"indexable"`
	NoIndex      *bool  `json:"noindex"`
	Bot          bool   `json:"bot"`
	Fields       []struct {
		Name  string `json:"name"`
		Value string `json:"value"`
	} `json:"fields"`
	FeatureApproval *struct {
		Automatic []string `json:"automatic"`
	} `json:"feature_approval"`
}

// refuses returns TRUE when the directory's copy of the account says no in any way it can: not discoverable,
// not indexable, asking search engines to stay away (noindex), automated, not letting the public feature it
// in a Collection (Mastodon 4.6), or carrying an opt-out marker.  A field the server does not send refuses
// nothing.
func (account mastodonDirectoryAccount) refuses() bool {

	if isRefused(account.Discoverable) || isRefused(account.Indexable) || (account.NoIndex != nil && *account.NoIndex) || account.Bot {
		return true
	}

	if (account.FeatureApproval != nil) && !slices.Contains(account.FeatureApproval.Automatic, "public") {
		return true
	}

	texts := []string{account.DisplayName, account.Note, account.Username}

	for _, field := range account.Fields {
		texts = append(texts, field.Name, field.Value)
	}

	return listingRefuses(texts...)
}

// isRefused returns TRUE for a flag that was sent as FALSE
func isRefused(flag *bool) bool {
	return (flag != nil) && !*flag
}

// discoverMastodonDirectory reads the local accounts in one server's profile directory, most recently active
// first.  Mastodon lists only accounts that chose to be in it.
func discoverMastodonDirectory(fetcher discoveryFetcher, host string) []discoveryCandidate {

	if !isDiscoveryHostname(host) {
		return nil
	}

	result := make([]discoveryCandidate, 0, discoveryDirectoryPageSize*discoveryDirectoryPages)

	for page := range discoveryDirectoryPages {

		offset := page * discoveryDirectoryPageSize
		accounts := make([]mastodonDirectoryAccount, 0)

		query := url.Values{}
		query.Set("local", "true")
		query.Set("order", "active")
		query.Set("limit", strconv.Itoa(discoveryDirectoryPageSize))
		query.Set("offset", strconv.Itoa(offset))

		if err := fetcher.GetJSON("https://"+host+"/api/v1/directory?"+query.Encode(), discoveryMaxResponse, &accounts); err != nil {
			break
		}

		for index, account := range accounts {

			if account.refuses() {
				continue
			}

			// RULE: A local account's id must be on the directory's own server; anything else is looked up
			// by its handle there instead, so a directory cannot point at another server's accounts
			actorRef := account.URI

			if httpsHostname(actorRef, false) != host {
				actorRef = handle(account.Username, host)
			}

			if actorRef != "" {
				result = append(result, discoveryCandidate{ActorRef: actorRef, Rank: offset + index + 1})
			}
		}

		if len(accounts) < discoveryDirectoryPageSize {
			break
		}
	}

	return result
}

/******************************************
 * PeerTube
 ******************************************/

type peerTubeInstances struct {
	Data []struct {
		Host   string `json:"host"`
		IsNSFW bool   `json:"isNSFW"`
	} `json:"data"`
}

type peerTubeVideos struct {
	Data []struct {
		IsLocal bool `json:"isLocal"`
		NSFW    bool `json:"nsfw"`
		Channel struct {
			URL         string `json:"url"`
			Name        string `json:"name"`
			Host        string `json:"host"`
			DisplayName string `json:"displayName"`
		} `json:"channel"`
		Account struct {
			DisplayName string `json:"displayName"`
		} `json:"account"`
	} `json:"data"`
}

// discoverPeerTube reads the healthy, not-NSFW instances in JoinPeerTube's index that host the most videos
// of their own, then the channels behind each one's most viewed local videos.  Instances ranked by their
// number of users, and channels listed by date, were mostly spam on 2026-12-01; videos people watch are not.
func discoverPeerTube(fetcher discoveryFetcher) []discoveryCandidate {

	instances := peerTubeInstances{}

	query := url.Values{}
	query.Set("healthy", "true")
	query.Set("sort", "-totalLocalVideos")
	query.Set("start", "0")
	query.Set("count", strconv.Itoa(discoveryPeerTubeInstances*2))

	if err := fetcher.GetJSON(discoveryPeerTubeIndexURL+"?"+query.Encode(), discoveryMaxResponse, &instances); err != nil {
		return nil
	}

	result := make([]discoveryCandidate, 0)
	read := 0

	for _, instance := range instances.Data {

		host := strings.ToLower(instance.Host)

		if instance.IsNSFW || !isDiscoveryHostname(host) {
			continue
		}

		if read++; read > discoveryPeerTubeInstances {
			break
		}

		videos := peerTubeVideos{}

		query := url.Values{}
		query.Set("isLocal", "true")
		query.Set("nsfw", "false")
		query.Set("sort", "-views")
		query.Set("start", "0")
		query.Set("count", strconv.Itoa(discoveryPeerTubeVideos))

		if err := fetcher.GetJSON("https://"+host+"/api/v1/videos?"+query.Encode(), discoveryMaxResponse, &videos); err != nil {
			continue
		}

		fromInstance := 0

		for _, video := range videos.Data {

			channel := video.Channel

			if fromInstance == discoveryMaxPerInstance {
				break
			}

			if !video.IsLocal || video.NSFW || !strings.EqualFold(channel.Host, host) {
				continue
			}

			if listingRefuses(channel.DisplayName, channel.Name, video.Account.DisplayName) {
				continue
			}

			actorRef := channel.URL

			if httpsHostname(actorRef, false) != host {
				actorRef = handle(channel.Name, host)
			}

			// A channel with several popular videos counts once toward the instance's share
			if (actorRef != "") && !containsCandidate(result, actorRef) {
				result = append(result, discoveryCandidate{ActorRef: actorRef})
				fromInstance++
			}
		}
	}

	return result
}

/******************************************
 * Owncast
 ******************************************/

type owncastDirectory struct {
	Sections []struct {
		Instances []struct {
			URL         string `json:"url"`
			Name        string `json:"name"`
			Description string `json:"description"`
			StreamTitle string `json:"streamTitle"`
			NSFW        bool   `json:"nsfw"`
			Tags        []struct {
				Name string `json:"name"`
			} `json:"tags"`
		} `json:"instances"`
	} `json:"sections"`
}

// owncastDefaultUsername is the federated username an Owncast server uses until its admin changes it
// (owncast config/defaults.go)
const owncastDefaultUsername = "streamer"

type nodeInfoLinks struct {
	Links []struct {
		Rel  string `json:"rel"`
		Href string `json:"href"`
	} `json:"links"`
}

type owncastNodeInfo struct {
	Software struct {
		Name string `json:"name"`
	} `json:"software"`
	Metadata struct {
		Federation struct {
			Username string `json:"username"`
		} `json:"federation"`
	} `json:"metadata"`
}

// owncastUsername reads an Owncast server's federated username from its NodeInfo, which Owncast serves only
// while federation is on.  Owncast's default robots.txt disallows /api, so its /api/config is never read,
// and it serves non-browser clients a homepage without its configuration.  Owncast builds before late 2026
// leave the username out of NodeInfo, so their default is tried; a server that changed it does not answer
// WebFinger for it, and is skipped then.  It returns "" for a server that is not Owncast or not federating.
func owncastUsername(fetcher discoveryFetcher, host string) string {

	links := nodeInfoLinks{}

	if err := fetcher.GetJSON("https://"+host+"/.well-known/nodeinfo", discoveryMaxResponse, &links); err != nil {
		return ""
	}

	for _, link := range links.Links {

		// RULE: Only NodeInfo 2.x, and only on the server that was asked
		if !strings.HasPrefix(link.Rel, "http://nodeinfo.diaspora.software/ns/schema/2.") || (httpsHostname(link.Href, false) != host) {
			continue
		}

		info := owncastNodeInfo{}

		if err := fetcher.GetJSON(link.Href, discoveryMaxResponse, &info); err != nil {
			return ""
		}

		if !strings.EqualFold(info.Software.Name, "owncast") {
			return ""
		}

		if username := info.Metadata.Federation.Username; username != "" {
			return username
		}

		return owncastDefaultUsername
	}

	return ""
}

// discoverOwncast reads the Owncast directory, which lists only servers whose admin opted in, live ones
// first, then reads each server's federated username from its NodeInfo (see owncastUsername).  A server with federation off has none.
func discoverOwncast(fetcher discoveryFetcher) []discoveryCandidate {

	directory := owncastDirectory{}

	if err := fetcher.GetJSON(discoveryOwncastIndexURL, discoveryMaxResponse, &directory); err != nil {
		return nil
	}

	result := make([]discoveryCandidate, 0)
	seen := make(map[string]bool)

	for _, section := range directory.Sections {
		for _, instance := range section.Instances {

			host := httpsHostname(instance.URL, false)

			if (host == "") || seen[host] || instance.NSFW {
				continue
			}

			texts := []string{instance.Name, instance.Description, instance.StreamTitle}

			for _, tag := range instance.Tags {
				texts = append(texts, tag.Name)
			}

			if listingRefuses(texts...) {
				continue
			}

			seen[host] = true

			if len(seen) > discoveryOwncastServers {
				return result
			}

			username := owncastUsername(fetcher, host)

			if actorRef := handle(username, host); actorRef != "" {
				result = append(result, discoveryCandidate{ActorRef: actorRef})
			}
		}
	}

	return result
}

/******************************************
 * WriteFreely
 ******************************************/

type writeFreelyInstance struct {
	URI               string `json:"uri"`
	Secure            bool   `json:"secure"`
	Reader            bool   `json:"reader"`
	OpenRegistrations bool   `json:"open_registrations"`
	Blogs             int    `json:"blogs"`
	Posts             int    `json:"posts"`
}

// isCommunity returns TRUE for an instance that runs a Reader over https, takes members by invitation or
// approval, and whose blogs average at least two posts.  On 2026-12-01 the open instances' Readers were
// mostly spam, and so were the closed ones holding one post per blog.
func (instance writeFreelyInstance) isCommunity() bool {
	return instance.Reader &&
		instance.Secure &&
		!instance.OpenRegistrations &&
		(instance.Blogs > 0) &&
		(instance.Posts >= 2*instance.Blogs) &&
		isDiscoveryHostname(instance.URI)
}

type writeFreelyReader struct {
	Data []struct {
		Collection *struct {
			Alias       string `json:"alias"`
			Title       string `json:"title"`
			Description string `json:"description"`
			Public      bool   `json:"public"`
		} `json:"collection"`
	} `json:"data"`
}

// discoverWriteFreely reads writefreely.org's list of instances, keeps the busiest communities (see
// isCommunity), and reads the blogs behind each one's newest posts.  The Reader lists only public blogs, and
// each blog is its own ActivityPub actor at /api/collections/{alias}.
func discoverWriteFreely(fetcher discoveryFetcher) []discoveryCandidate {

	instances := make(map[string]writeFreelyInstance)

	if err := fetcher.GetJSON(discoveryWriteFreelyIndex, discoveryMaxResponse, &instances); err != nil {
		return nil
	}

	hosts := make([]writeFreelyInstance, 0, len(instances))

	for _, instance := range instances {

		instance.URI = strings.ToLower(instance.URI)

		if instance.isCommunity() {
			hosts = append(hosts, instance)
		}
	}

	slices.SortFunc(hosts, func(a, b writeFreelyInstance) int {
		return cmp.Or(cmp.Compare(b.Posts, a.Posts), strings.Compare(a.URI, b.URI))
	})

	result := make([]discoveryCandidate, 0)

	for _, instance := range hosts[:min(len(hosts), discoveryWriteFreelyHosts)] {

		fromInstance := 0

		for page := range discoveryWriteFreelyPages {

			reader := writeFreelyReader{}

			if err := fetcher.GetJSON("https://"+instance.URI+"/read/api/posts?skip="+strconv.Itoa(page*10), discoveryMaxResponse, &reader); err != nil {
				break
			}

			for _, post := range reader.Data {

				collection := post.Collection

				if (collection == nil) || !collection.Public || !isDiscoveryUsername(collection.Alias) {
					continue
				}

				if listingRefuses(collection.Title, collection.Description, collection.Alias) {
					continue
				}

				actorRef := "https://" + instance.URI + "/api/collections/" + collection.Alias

				if (fromInstance < discoveryMaxPerInstance) && !containsCandidate(result, actorRef) {
					result = append(result, discoveryCandidate{ActorRef: actorRef})
					fromInstance++
				}
			}

			if len(reader.Data) < 10 {
				break
			}
		}
	}

	return result
}

/******************************************
 * Castopod
 ******************************************/

type castopodPodcast struct {
	Link            string   `json:"link"`
	Title           string   `json:"title"`
	Description     string   `json:"description"`
	ITunesAuthor    string   `json:"itunesAuthor"`
	Dead            looseInt `json:"dead"`
	Explicit        looseInt `json:"explicit"`
	PopularityScore looseInt `json:"popularityScore"`
}

// discoverCastopod reads the Castopod podcast index, keeps live, non-explicit podcasts, most popular first,
// and looks each one up by its handle, which is the last part of its page's address (https://host/@handle)
func discoverCastopod(fetcher discoveryFetcher) []discoveryCandidate {

	podcasts := make([]castopodPodcast, 0)

	if err := fetcher.GetJSON(discoveryCastopodIndexURL, discoveryMaxIndexResponse, &podcasts); err != nil {
		return nil
	}

	podcasts = slices.DeleteFunc(podcasts, func(podcast castopodPodcast) bool {
		return (podcast.Dead != 0) || (podcast.Explicit != 0)
	})

	slices.SortStableFunc(podcasts, func(a, b castopodPodcast) int {
		return cmp.Compare(b.PopularityScore, a.PopularityScore)
	})

	result := make([]discoveryCandidate, 0, discoveryCastopodPodcasts)

	for _, podcast := range podcasts {

		if listingRefuses(podcast.Title, podcast.Description, podcast.ITunesAuthor) {
			continue
		}

		parsed, err := url.Parse(podcast.Link)

		if err != nil {
			continue
		}

		username, found := strings.CutPrefix(strings.Trim(parsed.Path, "/"), "@")

		if !found {
			continue
		}

		if actorRef := handle(username, httpsHostname(podcast.Link, false)); actorRef != "" {
			result = append(result, discoveryCandidate{ActorRef: actorRef, Rank: len(result) + 1})
		}

		if len(result) == discoveryCastopodPodcasts {
			break
		}
	}

	return result
}

// looseInt decodes a JSON number, or a string holding one, as the Castopod index writes popularityScore
// both ways.  Anything else decodes as zero rather than failing the whole index.
type looseInt int

func (value *looseInt) UnmarshalJSON(data []byte) error {

	text := strings.Trim(string(data), `"`)

	if parsed, err := strconv.Atoi(text); err == nil {
		*value = looseInt(parsed)
	} else {
		*value = 0
	}

	return nil
}

/******************************************
 * Micro.blog
 ******************************************/

type microblogFeed struct {
	Items []struct {
		Author struct {
			Name      string `json:"name"`
			URL       string `json:"url"`
			Microblog struct {
				Username string `json:"username"`
			} `json:"_microblog"`
		} `json:"author"`
	} `json:"items"`
}

// discoverMicroblog reads Micro.blog's Discover feed.  A Micro.blog account federates as @username@ its own
// blog's hostname, and only once its owner turns ActivityPub on, so the rest are skipped when their handle
// does not resolve.
func discoverMicroblog(fetcher discoveryFetcher) []discoveryCandidate {

	feed := microblogFeed{}

	if err := fetcher.GetJSON(discoveryMicroblogDiscovery, discoveryMaxResponse, &feed); err != nil {
		return nil
	}

	result := make([]discoveryCandidate, 0, len(feed.Items))

	for _, item := range feed.Items {

		author := item.Author

		if listingRefuses(author.Name, author.Microblog.Username) {
			continue
		}

		// Micro.blog still lists some blogs at http addresses; the handle is looked up over https regardless
		if actorRef := handle(author.Microblog.Username, httpsHostname(author.URL, true)); actorRef != "" {
			result = append(result, discoveryCandidate{ActorRef: actorRef})
		}
	}

	return result
}

/******************************************
 * Inkwell
 ******************************************/

type sitemapURLSet struct {
	URLs []struct {
		Location     string `xml:"loc"`
		LastModified string `xml:"lastmod"`
	} `xml:"url"`
}

// inkwellReservedPaths are Inkwell's own pages that its sitemap lists beside the writers (apps/web sitemap.ts)
var inkwellReservedPaths = []string{
	"explore", "gazette", "for-writers", "switch", "about", "guide", "help", "circles", "transparency",
	"open-source", "ai", "roadmap", "polls", "developers", "guidelines", "terms", "privacy", "brand",
	"category", "tag", "settings", "admin", "api", "login", "get-started",
}

// discoverInkwell reads inkwell.social's sitemap.  A writer is listed as /{username}, and each public entry
// as /{username}/{slug} with the date it last changed, so a writer is a one-part path that also begins an
// entry's path.  It keeps writers with at least two entries, the newest changed within
// RemoteProfileActiveWindow, most recent first: a coarse first cut, because the outbox decides activity.
// Every Inkwell member federates as @username@inkwell.social, custom domain or not (FEDERATION.md).
func discoverInkwell(fetcher discoveryFetcher, now time.Time) []discoveryCandidate {

	body, err := fetcher.GetText(discoveryInkwellSitemap, discoveryMaxSitemapResponse)

	if err != nil {
		return nil
	}

	urlSet := sitemapURLSet{}

	if err := xml.Unmarshal([]byte(body), &urlSet); err != nil {
		return nil
	}

	type writer struct {
		username string
		entries  int
		latest   time.Time
	}

	profiles := make(map[string]bool)
	writers := make(map[string]*writer)

	for _, item := range urlSet.URLs {

		parsed, err := url.Parse(strings.TrimSpace(item.Location))

		if (err != nil) || (parsed.Scheme != "https") || !strings.EqualFold(parsed.Hostname(), discoveryInkwellHost) {
			continue
		}

		parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")

		if !isDiscoveryUsername(parts[0]) || slices.Contains(inkwellReservedPaths, strings.ToLower(parts[0])) {
			continue
		}

		username := parts[0]

		switch len(parts) {

		case 1:
			profiles[username] = true

		case 2:
			entry := writers[username]

			if entry == nil {
				entry = &writer{username: username}
				writers[username] = entry
			}

			entry.entries++

			if modified, err := time.Parse(time.RFC3339, strings.TrimSpace(item.LastModified)); err == nil && modified.After(entry.latest) && !modified.After(now.Add(remoteProfileMaxSkew)) {
				entry.latest = modified
			}
		}
	}

	oldest := now.Add(-model.RemoteProfileActiveWindow)
	active := make([]*writer, 0, len(writers))

	for username, entry := range writers {
		if profiles[username] && (entry.entries >= model.RemoteProfileMinPosts) && entry.latest.After(oldest) {
			active = append(active, entry)
		}
	}

	slices.SortFunc(active, func(a, b *writer) int {
		return cmp.Or(b.latest.Compare(a.latest), strings.Compare(a.username, b.username))
	})

	result := make([]discoveryCandidate, 0, min(len(active), discoveryInkwellWriters))

	for _, entry := range active[:min(len(active), discoveryInkwellWriters)] {
		if actorRef := handle(entry.username, discoveryInkwellHost); actorRef != "" {
			result = append(result, discoveryCandidate{ActorRef: actorRef, Rank: len(result) + 1})
		}
	}

	return result
}

/******************************************
 * HTTP
 ******************************************/

// discoveryHTTP reads JSON from public directories, honoring each host's robots.txt.  One is made for each
// run, so robots.txt is read at most once per host per run.
type discoveryHTTP struct {
	ctx             context.Context // The run's deadline; every request ends with it
	userAgent       string
	allowPrivateIPs bool
	robots          map[string]*robotstxt.RobotsData
	mutex           sync.Mutex

	// testTransport replaces the SSRF-guarded transport in tests only, so a test can answer over TLS from
	// httptest.  It is never set in production, and every rule above it (https only, the host's robots.txt,
	// same-host redirects, the size cap, the deadlines) still applies.
	testTransport http.RoundTripper
}

func newDiscoveryHTTP(ctx context.Context, userAgent string, allowPrivateIPs bool) *discoveryHTTP {
	return &discoveryHTTP{
		ctx:             ctx,
		userAgent:       userAgent,
		allowPrivateIPs: allowPrivateIPs,
		robots:          make(map[string]*robotstxt.RobotsData),
	}
}

// GetJSON reads one JSON document over https, through the SSRF-guarded client, if the host's robots.txt
// allows it
func (client *discoveryHTTP) GetJSON(rawURL string, maxSize int64, result any) error {

	const location = "service.discoveryHTTP.GetJSON"

	body, err := client.GetText(rawURL, maxSize)

	if err != nil {
		return derp.Wrap(err, location, "Reading discovery source")
	}

	if err := json.Unmarshal([]byte(body), result); err != nil {
		return derp.Wrap(err, location, "Decoding discovery source", hostnameOf(rawURL))
	}

	return nil
}

// hostnameOf names a URL's host in an error, never the whole URL
func hostnameOf(rawURL string) string {
	if parsed, err := url.Parse(rawURL); err == nil {
		return parsed.Hostname()
	}
	return ""
}

// GetText reads one document over https, through the SSRF-guarded client, if the host's robots.txt allows it
func (client *discoveryHTTP) GetText(rawURL string, maxSize int64) (string, error) {

	const location = "service.discoveryHTTP.GetText"

	parsed, err := url.Parse(rawURL)

	if (err != nil) || (parsed.Scheme != "https") || (parsed.Hostname() == "") {
		return "", derp.BadRequest(location, "Discovery reads https URLs only", hostnameOf(rawURL))
	}

	// Once the run's deadline has passed, every remaining request fails at once
	if err := client.ctx.Err(); err != nil {
		return "", derp.Wrap(err, location, "Discovery run is out of time")
	}

	if !client.robotsAllow(parsed) {
		return "", derp.Forbidden(location, "robots.txt does not allow this URL", parsed.Hostname(), parsed.Path)
	}

	ctx, cancel := context.WithTimeout(client.ctx, discoveryRequestTimeout)
	defer cancel()

	// RULE: The body is read as text and decoded by the caller, because remote picks a decoder by
	// Content-Type, and several sources serve their JSON as something else
	body := ""

	// RULE: A redirect may not leave the host whose robots.txt was read, nor leave https
	txn := remote.Get(rawURL).
		AllowHosts(parsed.Hostname()).
		WithRoundTripper(client.roundTripper).
		UserAgent(client.userAgent).
		Accept("application/json", "text/html").
		AllowPrivateIPs(client.allowPrivateIPs).
		MaxResponseSize(maxSize).
		WithContext(ctx).
		Result(&body)

	if err := txn.Send(); err != nil {
		return "", derp.Wrap(err, location, "Reading discovery source", parsed.Hostname())
	}

	return body, nil
}

// httpsOnly refuses any request, a redirect's included, that is not https
func httpsOnly(next http.RoundTripper) http.RoundTripper {
	return roundTripperFunc(func(request *http.Request) (*http.Response, error) {
		if request.URL.Scheme != "https" {
			return nil, derp.Forbidden("service.httpsOnly", "Discovery reads https URLs only", request.URL.Hostname())
		}
		return next.RoundTrip(request)
	})
}

// roundTripperFunc adapts a function to http.RoundTripper
type roundTripperFunc func(*http.Request) (*http.Response, error)

func (f roundTripperFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

// roundTripper returns the transport wrapper every request uses: https only, over the guarded transport
func (client *discoveryHTTP) roundTripper(next http.RoundTripper) http.RoundTripper {

	if client.testTransport != nil {
		next = client.testTransport
	}

	return httpsOnly(next)
}

// robotsAllow returns TRUE when the host's robots.txt lets Emissary read the URL.  A robots.txt that cannot
// be reached at all, or cannot be read whole, disallows the whole host for this run; one that is missing (4xx) allows everything; a
// server error (5xx) disallows everything, as RFC 9309 says.
func (client *discoveryHTTP) robotsAllow(target *url.URL) bool {

	host := strings.ToLower(target.Host)

	client.mutex.Lock()
	robots, cached := client.robots[host]
	client.mutex.Unlock()

	if !cached {
		robots = client.loadRobots(target.Scheme + "://" + host + "/robots.txt")
		client.mutex.Lock()
		client.robots[host] = robots
		client.mutex.Unlock()
	}

	if robots == nil {
		return false
	}

	return robots.TestAgent(target.RequestURI(), discoveryRobotsAgent)
}

// loadRobots reads and parses a robots.txt, or returns nil when it cannot be reached or parsed
func (client *discoveryHTTP) loadRobots(robotsURL string) *robotstxt.RobotsData {

	ctx, cancel := context.WithTimeout(client.ctx, discoveryRequestTimeout)
	defer cancel()

	body := ""

	txn := remote.Get(robotsURL).
		AllowHosts(hostnameOf(robotsURL)).
		WithRoundTripper(client.roundTripper).
		UserAgent(client.userAgent).
		Accept("text/plain").
		AllowPrivateIPs(client.allowPrivateIPs).
		MaxResponseSize(discoveryMaxRobotsResponse).
		WithContext(ctx).
		Result(&body)

	err := txn.Send()

	return parseRobots(txn.ResponseStatusCode(), err, body)
}

// parseRobots decides what a robots.txt answer allows, or returns nil to read nothing from the host.  No
// answer at all, or a success whose body could not be read whole (larger than the cap, or cut off), leaves
// nothing known, so nothing is read: treating the empty body as the answer would allow everything.  Past
// that, RFC 9309 as robotstxt implements it: a 4xx allows everything, and a 5xx disallows everything.
func parseRobots(statusCode int, err error, body string) *robotstxt.RobotsData {

	if (err != nil) && ((statusCode == 0) || ((statusCode >= 200) && (statusCode < 300))) {
		return nil
	}

	robots, err := robotstxt.FromStatusAndString(statusCode, body)

	if err != nil {
		return nil
	}

	return robots
}
