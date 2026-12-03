package service

import (
	"net/url"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"golang.org/x/net/html"
)

// fedidevs.com publishes starter packs: curated lists of fediverse accounts, each on its own page.  It offers
// no API, feed, or sitemap entry for them (anze3db/fedidevs, checked 2026-12-03), and its robots.txt disallows
// every URL with a query string for every crawler but Googlebot (`Disallow: /*?`), so only the first page of
// its listing and each pack's own page may be read.  It states no licence for its data, so the source is
// opt-in (model.DiscoverySourcesDefault leaves it out) and every page that shows one of its packs credits it.
const (
	DiscoveryReasonStarterPack   = "starter-pack"
	discoveryFediDevsHost        = "fedidevs.com"
	discoveryFediDevsListing     = "https://fedidevs.com/starter-packs/"
	discoveryFediDevsMaxPacks    = 30
	discoveryFediDevsMaxPage     = 2 << 20 // A pack's page is about 120 KiB, the listing about 400 KiB
	discoveryFediDevsMaxSlug     = 64
	discoveryFediDevsCardID      = "pack-account-card-"
	discoveryFediDevsTitleSuffix = " - Mastodon Starter Pack"
)

// discoverFediDevs reads fedidevs.com's starter packs: the packs on the first page of its listing, at most
// discoveryFediDevsMaxPacks, and each pack's own page.  A page that cannot be read, or holds no member, is
// skipped.  Each pack is stamped with `now` and its place in the listing.
func discoverFediDevs(fetcher discoveryFetcher, now time.Time) []model.RemotePack {

	listing, err := fetcher.GetText(discoveryFediDevsListing, discoveryFediDevsMaxPage)

	if err != nil {
		return nil
	}

	result := make([]model.RemotePack, 0, discoveryFediDevsMaxPacks)

	for _, packURL := range parseFediDevsListing(listing) {

		page, err := fetcher.GetText(packURL, discoveryFediDevsMaxPage)

		if err != nil {
			continue
		}

		pack, ok := parseFediDevsPack(page)

		if !ok {
			continue
		}

		pack.SourceURL = packURL
		pack.Source = model.DiscoverySourceFediDevs
		pack.Rank = len(result) + 1
		pack.FetchedDate = now.Unix()
		result = append(result, pack)
	}

	return result
}

// parseFediDevsListing returns the address of every pack the listing links to (`/s/{slug}/`), each once, in
// the listing's order, at most discoveryFediDevsMaxPacks.  Anything else it links to is ignored.
func parseFediDevsListing(body string) []string {

	result := make([]string, 0, discoveryFediDevsMaxPacks)
	tokenizer := html.NewTokenizer(strings.NewReader(body))

	for len(result) < discoveryFediDevsMaxPacks {

		tokenType := tokenizer.Next()

		if tokenType == html.ErrorToken {
			break
		}

		if (tokenType != html.StartTagToken) && (tokenType != html.SelfClosingTagToken) {
			continue
		}

		token := tokenizer.Token()

		if token.Data != "a" {
			continue
		}

		if packURL := fediDevsPackURL(htmlAttribute(token, "href")); (packURL != "") && !containsString(result, packURL) {
			result = append(result, packURL)
		}
	}

	return result
}

// fediDevsPackURL returns the canonical https address of a pack page from a link to it (relative or absolute,
// on fedidevs.com only), or "" for anything else
func fediDevsPackURL(href string) string {

	parsed, err := url.Parse(strings.TrimSpace(href))

	if (err != nil) || (parsed.RawQuery != "") || (parsed.User != nil) {
		return ""
	}

	if parsed.Host != "" && ((parsed.Scheme != "https") || !strings.EqualFold(parsed.Host, discoveryFediDevsHost)) {
		return ""
	}

	parts := strings.Split(strings.Trim(parsed.Path, "/"), "/")

	if (len(parts) != 2) || (parts[0] != "s") || !isFediDevsSlug(parts[1]) {
		return ""
	}

	return "https://" + discoveryFediDevsHost + "/s/" + parts[1] + "/"
}

// isFediDevsSlug accepts the characters fedidevs writes in a pack's address (URL-safe base64)
func isFediDevsSlug(value string) bool {

	if (value == "") || (len(value) > discoveryFediDevsMaxSlug) {
		return false
	}

	for _, r := range value {
		switch {
		case (r >= 'a') && (r <= 'z'), (r >= 'A') && (r <= 'Z'), (r >= '0') && (r <= '9'), (r == '_'), (r == '-'):
		default:
			return false
		}
	}

	return true
}

// parseFediDevsPack reads a pack's page: its name (og:title, else <title>, without fedidevs' suffix), its
// description (the description meta, else og:description), and its members, one per account card
// (an element whose id begins "pack-account-card-"), each the first link in its card to a profile at
// https://{host}/@{username}, read as the handle @username@host.  It returns FALSE for a page with no name or
// no member, so markup it no longer understands contributes nothing rather than something wrong.
func parseFediDevsPack(body string) (model.RemotePack, bool) {

	pack := model.NewRemotePack()
	tokenizer := html.NewTokenizer(strings.NewReader(body))

	title := ""
	ogTitle := ""
	description := ""
	ogDescription := ""
	inTitle := false
	cardOpen := false // Inside an account card whose profile link has not been read yet

	for len(pack.Members) < model.RemotePackMaxMembers {

		tokenType := tokenizer.Next()

		if tokenType == html.ErrorToken {
			break
		}

		switch tokenType {

		case html.TextToken:
			if inTitle && (title == "") {
				title = strings.TrimSpace(string(tokenizer.Text()))
			}

		case html.EndTagToken:
			if name, _ := tokenizer.TagName(); string(name) == "title" {
				inTitle = false
			}

		case html.StartTagToken, html.SelfClosingTagToken:

			token := tokenizer.Token()

			switch token.Data {

			case "title":
				inTitle = (tokenType == html.StartTagToken)

			case "meta":
				content := htmlAttribute(token, "content")

				switch {
				case htmlAttribute(token, "property") == "og:title":
					ogTitle = content
				case htmlAttribute(token, "name") == "description":
					description = content
				case htmlAttribute(token, "property") == "og:description":
					ogDescription = content
				}

			case "div":
				if strings.HasPrefix(htmlAttribute(token, "id"), discoveryFediDevsCardID) {
					cardOpen = true
				}

			case "a":
				if !cardOpen {
					continue
				}

				if member := fediDevsMemberHandle(htmlAttribute(token, "href")); member != "" {
					cardOpen = false

					if !containsString(pack.Members, member) {
						pack.Members = append(pack.Members, member)
					}
				}
			}
		}
	}

	pack.Name = fediDevsText(strings.TrimSuffix(firstNonEmpty(strings.TrimSpace(ogTitle), strings.TrimSpace(title)), discoveryFediDevsTitleSuffix), model.RemotePackMaxNameLength)
	pack.Description = fediDevsText(firstNonEmpty(strings.TrimSpace(description), strings.TrimSpace(ogDescription)), model.RemotePackMaxDescriptionLen)

	if (pack.Name == "") || (len(pack.Members) == 0) {
		return pack, false
	}

	// fedidevs.com sets no topic, so the pack's name and description decide (recomputed on every read)
	pack.Topics = model.DeriveTopics(pack.Name, pack.Description)
	pack.TopicsDerived = (len(pack.Topics) > 0)

	return pack, true
}

// fediDevsMemberHandle reads a profile link (https://{host}/@{username}) as the WebFinger handle
// @username@host, or returns "" for any other link
func fediDevsMemberHandle(href string) string {

	parsed, err := url.Parse(strings.TrimSpace(href))

	if (err != nil) || (parsed.Scheme != "https") || (parsed.User != nil) || (parsed.Port() != "") || (parsed.RawQuery != "") {
		return ""
	}

	path := strings.Trim(parsed.Path, "/")

	if !strings.HasPrefix(path, "@") || strings.Contains(path, "/") {
		return ""
	}

	return handle(strings.TrimPrefix(path, "@"), parsed.Hostname())
}

// htmlAttribute returns the value of one attribute of an HTML start tag, or ""
func htmlAttribute(token html.Token, name string) string {

	for _, item := range token.Attr {
		if item.Key == name {
			return item.Val
		}
	}

	return ""
}

// fediDevsText collapses a plain-text value's whitespace and keeps at most `limit` characters of it
func fediDevsText(value string, limit int) string {
	return strings.TrimSpace(truncateRunes(strings.Join(strings.Fields(value), " "), limit))
}

// containsString returns TRUE when the slice holds the value
func containsString(values []string, value string) bool {

	for _, item := range values {
		if item == value {
			return true
		}
	}

	return false
}

/******************************************
 * Storing
 ******************************************/

// remotePacks returns the RemotePack collection
func (service *RemoteProfile) remotePacks(session data.Session) data.Collection {
	return session.Collection("RemotePack")
}

// discoverPacks runs a source that publishes starter packs: it stores each pack (one upsert, guarded by its
// read date), queues a read of every member, and purges the source's packs not listed for
// model.RemotePackRetention.  It returns how many members it queued.
func (service *RemoteProfile) discoverPacks(session data.Session, packs []model.RemotePack, now time.Time) int {

	const location = "service.RemoteProfile.discoverPacks"

	count := 0
	queued := make(map[string]bool)

	for index := range packs {

		pack := &packs[index]

		if err := queries.UpsertRemotePack(session.Context(), service.remotePacks(session), pack, now.UnixMilli()); err != nil {
			derp.Report(derp.Wrap(err, location, "Saving RemotePack", pack.SourceURL))
			continue
		}

		for _, member := range pack.Members {

			if queued[member] {
				continue
			}

			queued[member] = true
			service.Queue(session, member, model.RemoteProfileSource{Name: pack.Source, Reason: DiscoveryReasonStarterPack, Rank: pack.Rank})
			count++
		}
	}

	if err := queries.PurgeRemotePacks(session.Context(), service.remotePacks(session), model.DiscoverySourceFediDevs, now.Add(-model.RemotePackRetention).Unix()); err != nil {
		derp.Report(derp.Wrap(err, location, "Purging RemotePacks"))
	}

	return count
}

// QueryRemotePacks returns the packs a source listed within model.RemotePackMaxAge, in the source's order, at
// most maxPacks
func (service *RemoteProfile) QueryRemotePacks(session data.Session, source string, now time.Time, maxPacks int) ([]model.RemotePack, error) {

	result := make([]model.RemotePack, 0)

	criteria := exp.Equal("source", source).AndGreaterOrEqual("fetchedDate", now.Add(-model.RemotePackMaxAge).Unix())

	if err := service.remotePacks(session).Query(&result, notDeleted(criteria), option.SortAsc("rank"), option.MaxRows(int64(maxPacks))); err != nil {
		return nil, derp.Wrap(err, "service.RemoteProfile.QueryRemotePacks", "Querying RemotePacks", source)
	}

	return result, nil
}

// QueryByHandles returns the stored profiles with these WebFinger handles (@user@host)
func (service *RemoteProfile) QueryByHandles(session data.Session, handles []string) ([]model.RemoteProfile, error) {

	result := make([]model.RemoteProfile, 0, len(handles))

	if len(handles) == 0 {
		return result, nil
	}

	if err := service.collection(session).Query(&result, notDeleted(exp.In("handle", handles))); err != nil {
		return nil, derp.Wrap(err, "service.RemoteProfile.QueryByHandles", "Querying RemoteProfiles")
	}

	return result, nil
}
