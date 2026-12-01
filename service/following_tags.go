package service

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// SaveTagNewsItem adds a post that a followed hashtag brought to one User's newsfeed, or adds the
// matched tags to the NewsItem they already have for it.  It returns TRUE if anything was saved.
//
// The NewsItem's origin is the post's AUTHOR with type TAG, so the post shows as theirs (Mastodon
// style), never as a boost by the relay that delivered it, and MatchedTags names the followed tags
// ("via #apple").  It carries no FollowingID: no Following exists for a tag, and none is ever made
// for a relay.  The User's own rules apply exactly as they do to a followed source: a blocked or muted
// domain, author, hashtag, or quoted post drops it (R18, D12).  A post by the User themself is
// skipped, as Mastodon's FeedManager#filter_from_tags? skips it.  No notification is sent.
func (service *Following) SaveTagNewsItem(session data.Session, userID primitive.ObjectID, document streams.Document, values []string) (bool, error) {

	const location = "service.Following.SaveTagNewsItem"

	if userID.IsZero() || (len(values) == 0) || (document.ID() == "") {
		return false, nil
	}

	walk := primaryPostWalk{
		ruleService: service.ruleService,
		session:     session,
		userID:      userID,
		now:         time.Now().Unix(),
		seen:        make(map[string]bool),
	}

	// RULE: a blocked or muted domain drops the post before anything about it is read
	hostFiltered, err := walk.hostFiltered(document.ID())

	if err != nil {
		return false, derp.Wrap(err, location, "Checking domain rules", document.ID())
	}

	if hostFiltered {
		return false, nil
	}

	// RULE: the post's author, its hashtags, and anything it quotes pass the User's rules
	objectFiltered, err := walk.objectFiltered(document)

	if err != nil {
		return false, derp.Wrap(err, location, "Checking rules", document.ID())
	}

	if objectFiltered {
		return false, nil
	}

	author := document.AttributedTo()
	authorID := author.ID()

	// RULE: a User's own post never comes back to them through a tag they follow
	if authorID == service.host+"/@"+userID.Hex() {
		return false, nil
	}

	newsItem := getNewsItem(userID, document)
	newsItem.AddReference(tagOrigin(author))
	newsItem.MatchedTags = append(newsItem.MatchedTags, values...)

	save, _, err := service.saveUniqueNewsItem(session, newsItem)

	if err != nil {
		return false, derp.Wrap(err, location, "Saving NewsItem", userID, document.ID())
	}

	return save != newsItemUnchanged, nil
}

// tagOrigin returns the OriginLink of a post that a followed hashtag brought: its author, so the
// post reads as theirs.  The author is usually a bare link, and loading it is a cache hit for any
// post that was just fetched; if it cannot be loaded, the link alone still names the author.
func tagOrigin(author streams.Document) model.OriginLink {

	result := model.OriginLink{
		Type: model.OriginTypeTag,
		URL:  author.ID(),
	}

	if loaded, err := author.Load(); err == nil {
		author = loaded
	}

	result.Label = author.Name()

	if result.Label == "" {
		result.Label = author.PreferredUsername()
	}

	result.IconURL = author.Icon().Href()
	return result
}

// offerToTagFollowers queues, post-commit, a fan-out of a post this server just received through a
// followed source, when any local User follows one of its hashtags.  This is how a tag follower sees
// posts from accounts nobody on a relay subscribed to, as Mastodon fans out every public post it
// receives.  Only a post itself counts, or the post a Create or Update carries: a boost is not offered.
func (service *Following) offerToTagFollowers(session data.Session, document streams.Document) error {

	switch document.Type() {
	case vocab.ActivityTypeCreate, vocab.ActivityTypeUpdate:
		document = document.Object().LoadLink()
	}

	values := TagFanOutValues(document, time.Now(), tagFanOutMaxAge)

	if len(values) == 0 {
		return nil
	}

	hasFollowers, err := service.tagFollowService.HasFollowers(session, values)

	if err != nil {
		return derp.Wrap(err, "service.Following.offerToTagFollowers", "Checking for tag followers", document.ID())
	}

	if hasFollowers {
		publishTagFanOut(session, service.queue, service.hostname, document.ID())
	}

	return nil
}

// publishTagFanOut queues, post-commit, the fan-out of one post to its tag followers.  The signature
// collapses the same post arriving through several relays or followed sources at once.
func publishTagFanOut(session data.Session, q *queue.Queue, hostname string, url string) {
	postcommit.Publish(session, q, TaskTagFanOut,
		mapof.Any{"hostname": hostname, "url": url},
		queue.WithSignature(TaskTagFanOut+":"+hostname+":"+url),
	)
}
