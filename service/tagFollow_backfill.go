package service

import (
	"context"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/remote"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

const (
	tagBackfillPerHost     = 20                 // Posts asked of each server (Mastodon's default page)
	tagBackfillMaxItems    = 10                 // Posts loaded and offered per backfill, newest first
	tagBackfillMaxAge      = 7 * 24 * time.Hour // Oldest post a backfill brings
	tagBackfillHostTimeout = 6 * time.Second    // Longest one server may take to answer
	tagBackfillMaxResponse = 4 << 20            // Largest timeline page read
)

// tagTimelineStatus is the part of a Mastodon API Status that a backfill reads.  Only the URI is
// trusted, and only as an address: the post itself is loaded through the ActivityPub client, and
// its own `to`, `published`, and tags decide whether it is offered.
type tagTimelineStatus struct {
	URI        string          `json:"uri"`
	Visibility string          `json:"visibility"`
	CreatedAt  string          `json:"created_at"`
	Reblog     json.RawMessage `json:"reblog"`
}

// Backfill fills a newly followed hashtag with recent public posts, for one User, so their feed has
// something in it before the relay delivers anything (an improvement on Mastodon, which shows a
// followed tag's posts only from the moment of following).  It asks each of the domain's backfill
// servers for its public tag timeline (GET /api/v1/timelines/tag/{tag}, unauthenticated, through the
// SSRF-guarded client), keeps the newest tagBackfillMaxItems distinct public posts, loads each one as
// an ActivityPub document, and offers it to this User alone.  A server that refuses, times out, or is
// not Mastodon-compatible contributes nothing.  It returns how many NewsItems were saved.
//
// It runs outside any transaction (a dozen fetches can outlast MongoDB's transaction limit), and does
// nothing if the User has stopped following the tag in the meantime.
func (service *TagFollow) Backfill(session data.Session, userID primitive.ObjectID, value string) (int, error) {

	const location = "service.TagFollow.Backfill"

	tagFollow := model.NewTagFollow()

	if err := service.LoadByValue(session, userID, value, &tagFollow); err != nil {

		if derp.IsNotFound(err) {
			return 0, nil
		}

		return 0, derp.Wrap(err, location, "Loading TagFollow", value)
	}

	hosts := service.backfillHosts()
	uris := service.fetchTagTimelines(hosts, value, time.Now())
	count := 0

	log.Debug().Str("tag", value).Strs("hosts", hosts).Int("posts", len(uris)).Msg("Backfilling followed hashtag")

	for _, postURI := range uris {

		// A post that cannot be loaded (gone, refused by a rule, or not ActivityPub) is skipped
		document, err := service.loadDocument(postURI)

		if err != nil {
			log.Debug().Str("url", postURI).Err(err).Msg("Skipping a backfill post that cannot be loaded")
			continue
		}

		saved, err := service.FanOut(session, document, tagBackfillMaxAge, userID)

		if err != nil {
			return count, derp.Wrap(err, location, "Offering post", postURI)
		}

		count += saved
	}

	return count, nil
}

// fetchTagTimelines asks every host for its public posts under a tag, concurrently, and returns the
// newest tagBackfillMaxItems distinct public, original posts, by URI
func (service *TagFollow) fetchTagTimelines(hosts []string, value string, now time.Time) []string {

	allowPrivateIPs := service.allowPrivateIPs()
	results := make([][]tagTimelineStatus, len(hosts))

	var waitGroup sync.WaitGroup

	for index, host := range hosts {

		waitGroup.Add(1)

		go func(index int, host string) {
			defer waitGroup.Done()
			defer func() {
				_ = recover() // A malformed answer must never take the worker down
			}()
			results[index] = fetchTagTimeline(host, value, allowPrivateIPs)
		}(index, host)
	}

	waitGroup.Wait()

	return mergeTagTimelines(results, now)
}

// fetchTagTimeline reads one server's public timeline for a tag.  Any failure yields nothing.
func fetchTagTimeline(host string, value string, allowPrivateIPs bool) []tagTimelineStatus {

	ctx, cancel := context.WithTimeout(context.Background(), tagBackfillHostTimeout)
	defer cancel()

	statuses := make([]tagTimelineStatus, 0)

	txn := remote.Get(uri.GuessProtocolForHostname(host)+host+"/api/v1/timelines/tag/"+url.PathEscape(value)).
		Query("limit", strconv.Itoa(tagBackfillPerHost)).
		Accept("application/json").
		AllowPrivateIPs(allowPrivateIPs).
		MaxResponseSize(tagBackfillMaxResponse).
		WithContext(ctx).
		Result(&statuses)

	if err := txn.Send(); err != nil {
		return nil
	}

	return statuses
}

// mergeTagTimelines drops boosts, non-public, undated, and old statuses, and repeats (the same post
// reaches many servers), and returns the URIs of the newest tagBackfillMaxItems
func mergeTagTimelines(results [][]tagTimelineStatus, now time.Time) []string {

	type candidate struct {
		uri     string
		created time.Time
	}

	seen := make(map[string]bool)
	candidates := make([]candidate, 0)

	for _, statuses := range results {
		for _, status := range statuses {

			if status.URI == "" || seen[status.URI] {
				continue
			}

			if (len(status.Reblog) > 0) && (string(status.Reblog) != "null") {
				continue
			}

			if status.Visibility != "public" {
				continue
			}

			created, err := time.Parse(time.RFC3339, status.CreatedAt)

			if err != nil || now.Sub(created) > tagBackfillMaxAge {
				continue
			}

			seen[status.URI] = true
			candidates = append(candidates, candidate{uri: status.URI, created: created})
		}
	}

	slices.SortStableFunc(candidates, func(a candidate, b candidate) int {
		return b.created.Compare(a.created)
	})

	result := make([]string, 0, tagBackfillMaxItems)

	for _, item := range candidates {

		result = append(result, item.uri)

		if len(result) == tagBackfillMaxItems {
			break
		}
	}

	return result
}
