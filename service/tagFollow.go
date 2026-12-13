package service

import (
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/schema"
	"github.com/benpate/turbine/queue"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// Task names for followed hashtags.  The consumer dispatches on these, so renaming one strands
// any task already queued under the old name.
const (
	// TaskRelaySubscriptionSync makes one relay subscription match its demand (args: kind, value)
	TaskRelaySubscriptionSync = "RelaySubscription-Sync"

	// TaskRelaySubscriptionSweep re-sends unaccepted Follows, Undoes orphans, and ages out tag items
	TaskRelaySubscriptionSweep = "RelaySubscription-Sweep"

	// TaskTagFanOut offers one post to every local User who follows one of its hashtags (args: url)
	TaskTagFanOut = "TagFollow-FanOut"

	// TaskTagBackfill fills a newly followed hashtag from public tag timelines (args: userId, value)
	TaskTagBackfill = "TagFollow-Backfill"
)

// tagFanOutMaxAge is the oldest post that a relay or a followed source can bring to a tag's
// followers.  Mastodon uses six hours for remote posts; relays and polls deliver late often
// enough that two days keeps what is still a conversation, and drops what is history.
const tagFanOutMaxAge = 48 * time.Hour

// tagFanOutMaxSkew is how far in the future a post's `published` may be and still reach a tag's
// followers.  A newsfeed ranks by publish date, so a post dated next week would sit at the top of
// every follower's feed until it aged out; five minutes covers honest clock drift.
const tagFanOutMaxSkew = 5 * time.Minute

// TagFanOutMaxAge returns the oldest post that a relay or a followed source can bring to a tag's followers
func TagFanOutMaxAge() time.Duration {
	return tagFanOutMaxAge
}

// TagFollowMaxPerUser is the most hashtags one User may follow.  Mastodon sets no such limit (it
// rate-limits follows to 400 a day instead), but every new follow here reaches other servers: a
// relay Follow and a backfill of up to four tag timelines.  A hundred is more than any onboarding
// list asks for (model.Interests maps to fewer), and enough for a reader of many topics.
const TagFollowMaxPerUser = 100

// TagFollowMaxPerRequest is the most hashtags one request may follow or unfollow.  Mastodon's API
// takes one tag per call; this bounds the htmx step, which takes a list.
const TagFollowMaxPerRequest = 20

// indirectItemRetention is how long a NewsItem that only a followed hashtag or a saved Collection brought
// stays in the feed once nobody has responded to it.  Nothing else ages these out (see queries.NewsFeedPurgeIndirectItems).
const indirectItemRetention = 14 * 24 * time.Hour

// tagFanOutObjectTypes are the post types that reach a tag's followers.  Activities (a boost, a
// Like) never do, and neither do actors, tombstones, or collections.
var tagFanOutObjectTypes = []string{"Article", "Audio", "Document", "Event", "Image", "Note", "Page", "Question", "Video"}

// TagFollow manages the hashtags that each local User follows (Mastodon's followed tags), and the
// fan-out that brings tagged posts into their newsfeeds.  See AGENTS.md for the design.
type TagFollow struct {
	followingService *Following
	searchTagService *SearchTag
	queue            *queue.Queue
	host             string
	hostname         string
	backfillHosts    func() []string                            // Servers whose tag timelines fill a new follow
	allowPrivateIPs  func() bool                                // Whether this instance may reach private addresses
	loadDocument     func(url string) (streams.Document, error) // Loads a document as the @application actor
}

// NewTagFollow returns a fully initialized TagFollow service
func NewTagFollow() TagFollow {
	return TagFollow{}
}

/******************************************
 * Lifecycle Methods
 ******************************************/

// Refresh updates any stateful data that is cached inside this service.
func (service *TagFollow) Refresh(factory *Factory) {
	service.followingService = factory.Following()
	service.searchTagService = factory.SearchTag()
	service.queue = factory.Queue()
	service.host = factory.Host()
	service.hostname = factory.Hostname()

	domainService := factory.Domain()
	activityService := factory.ActivityStream()

	service.backfillHosts = func() []string {
		return domainService.Cached().TagBackfillHosts()
	}

	service.allowPrivateIPs = activityService.AllowPrivateIPs

	service.loadDocument = func(url string) (streams.Document, error) {
		return activityService.AppClient().Load(url)
	}
}

// Close stops any background processes controlled by this service
func (service *TagFollow) Close() {
	// Nothing to do here.
}

/******************************************
 * Common Data Methods
 ******************************************/

// collection returns the TagFollow collection for the provided database session
func (service *TagFollow) collection(session data.Session) data.Collection {
	return session.Collection("TagFollow")
}

// Query returns the TagFollows that match the provided criteria
func (service *TagFollow) Query(session data.Session, criteria exp.Expression, options ...option.Option) ([]model.TagFollow, error) {
	result := make([]model.TagFollow, 0)
	err := service.collection(session).Query(&result, notDeleted(criteria), options...)
	return result, err
}

// Count returns the number of TagFollows that match the provided criteria
func (service *TagFollow) Count(session data.Session, criteria exp.Expression) (int64, error) {
	return service.collection(session).Count(notDeleted(criteria))
}

// Load retrieves a TagFollow from the database
func (service *TagFollow) Load(session data.Session, criteria exp.Expression, tagFollow *model.TagFollow) error {

	if err := service.collection(session).Load(notDeleted(criteria), tagFollow); err != nil {
		return derp.Wrap(err, "service.TagFollow.Load", "Loading TagFollow", criteria)
	}

	return nil
}

// Save adds/updates a TagFollow in the database
func (service *TagFollow) Save(session data.Session, tagFollow *model.TagFollow, note string) error {

	const location = "service.TagFollow.Save"

	if _, err := service.Schema().Validate(tagFollow); err != nil {
		return derp.Wrap(err, location, "Validating TagFollow", tagFollow.TagFollowID)
	}

	if err := service.collection(session).Save(tagFollow, note); err != nil {
		return derp.Wrap(err, location, "Saving TagFollow", tagFollow.TagFollowID)
	}

	return nil
}

// hardDelete removes a TagFollow outright.  A follow has no federated identity, and keeping a
// soft-deleted row would only make every demand count filter it out.
func (service *TagFollow) hardDelete(session data.Session, tagFollow *model.TagFollow) error {

	if err := service.collection(session).HardDelete(exp.Equal("_id", tagFollow.TagFollowID)); err != nil {
		return derp.Wrap(err, "service.TagFollow.hardDelete", "Deleting TagFollow", tagFollow.TagFollowID)
	}

	return nil
}

// Schema returns the rosetta schema that describes a TagFollow
func (service *TagFollow) Schema() schema.Schema {
	return schema.New(model.TagFollowSchema())
}

/******************************************
 * Custom Queries
 ******************************************/

// LoadByValue loads the User's follow of one normalized hashtag value
func (service *TagFollow) LoadByValue(session data.Session, userID primitive.ObjectID, value string, tagFollow *model.TagFollow) error {
	return service.Load(session, exp.Equal("userId", userID).AndEqual("value", value), tagFollow)
}

// QueryByUser returns the hashtags a User follows, newest first
func (service *TagFollow) QueryByUser(session data.Session, userID primitive.ObjectID, criteria exp.Expression, options ...option.Option) ([]model.TagFollow, error) {
	criteria = exp.And(criteria, exp.Equal("userId", userID))
	options = append(options, option.SortDesc("createDate"))
	return service.Query(session, criteria, options...)
}

// IsFollowing returns TRUE if the User follows the named hashtag (in any spelling)
func (service *TagFollow) IsFollowing(session data.Session, userID primitive.ObjectID, name string) (bool, error) {

	value, ok := model.NormalizeHashtag(name)

	if !ok || userID.IsZero() {
		return false, nil
	}

	count, err := service.Count(session, exp.Equal("userId", userID).AndEqual("value", value))

	if err != nil {
		return false, derp.Wrap(err, "service.TagFollow.IsFollowing", "Counting TagFollows", value)
	}

	return count > 0, nil
}

// CountFollowers returns how many local Users follow a normalized hashtag value
func (service *TagFollow) CountFollowers(session data.Session, value string) (int64, error) {
	return service.Count(session, exp.Equal("value", value))
}

// HasFollowers returns TRUE if any local User follows any of the normalized hashtag values
func (service *TagFollow) HasFollowers(session data.Session, values []string) (bool, error) {

	if len(values) == 0 {
		return false, nil
	}

	result := make([]model.TagFollow, 0, 1)

	if err := service.collection(session).Query(&result, notDeleted(exp.In("value", values)), option.Fields("_id"), option.MaxRows(1)); err != nil {
		return false, derp.Wrap(err, "service.TagFollow.HasFollowers", "Querying TagFollows", values)
	}

	return len(result) > 0, nil
}

// DistinctValues returns every hashtag value that at least one local User follows
func (service *TagFollow) DistinctValues(session data.Session) ([]string, error) {
	return queries.TagFollowDistinctValues(session.Context(), service.collection(session))
}

/******************************************
 * Following and Unfollowing
 ******************************************/

// Follow makes the User follow a hashtag, as Mastodon's POST /api/v1/tags/:name/follow does.  It is
// idempotent: following a tag already followed returns the existing record and queues nothing.  An
// invalid name is a 400, a tag the domain owner has blocked (a BLOCKED SearchTag) is a 403, and a new
// tag past TagFollowMaxPerUser is a 422.  A new follow queues, post-commit, the relay subscription
// sync for the tag and a backfill for this User.
func (service *TagFollow) Follow(session data.Session, userID primitive.ObjectID, name string) (model.TagFollow, error) {

	const location = "service.TagFollow.Follow"

	result := model.NewTagFollow()

	if userID.IsZero() {
		return result, derp.Unauthorized(location, "A User is required to follow a hashtag")
	}

	value, ok := model.NormalizeHashtag(name)

	if !ok {
		return result, derp.BadRequest(location, "Invalid hashtag", name)
	}

	// RULE: A tag the domain owner blocked can never be followed
	blocked, err := service.isBlocked(session, value)

	if err != nil {
		return result, derp.Wrap(err, location, "Checking blocked hashtags", value)
	}

	if blocked {
		return result, derp.Forbidden(location, "This hashtag cannot be followed", value)
	}

	// Idempotent: an existing follow is returned unchanged
	if err := service.LoadByValue(session, userID, value, &result); err == nil {
		return result, nil
	} else if !derp.IsNotFound(err) {
		return result, derp.Wrap(err, location, "Loading TagFollow", value)
	}

	// RULE: A User follows at most TagFollowMaxPerUser hashtags.  This is a count and then an insert,
	// so two follows on two servers at the same moment can each pass it once; the bound, not the
	// exact number, is what keeps one account from sending thousands of relay Follows and backfills.
	count, err := service.Count(session, exp.Equal("userId", userID))

	if err != nil {
		return result, derp.Wrap(err, location, "Counting TagFollows", userID)
	}

	if count >= TagFollowMaxPerUser {
		return result, errTagFollowLimit(location, value)
	}

	result.UserID = userID
	result.Name = hashtagDisplayName(name, value)
	result.Value = value

	if err := service.Save(session, &result, "Followed"); err != nil {

		// RULE: Two requests following the same tag at once both reach this insert, and the unique
		// index refuses the second.  Outside a transaction the winner can be reloaded; inside one,
		// the transaction is already aborted and the conflict goes back to the caller.
		winner := model.NewTagFollow()

		if derp.IsConflict(err) && (service.LoadByValue(session, userID, value, &winner) == nil) {
			return winner, nil
		}

		return result, derp.Wrap(err, location, "Saving TagFollow", value)
	}

	// A new follower may be the tag's first, and always wants posts now
	service.publishSync(session, model.RelaySubscriptionKindTag, value)
	service.publishBackfill(session, userID, value)

	return result, nil
}

// FollowInterests follows the hashtags for the named onboarding interests (model.InterestHashtags),
// skipping any the domain owner has blocked, and stopping quietly at TagFollowMaxPerUser, so a User
// who already follows many tags still finishes onboarding.  The caller is responsible for the User's
// consent.
func (service *TagFollow) FollowInterests(session data.Session, userID primitive.ObjectID, interestNames ...string) ([]model.TagFollow, error) {

	const location = "service.TagFollow.FollowInterests"

	hashtags := model.InterestHashtags(interestNames...)
	result := make([]model.TagFollow, 0, len(hashtags))

	for _, hashtag := range hashtags {

		tagFollow, err := service.Follow(session, userID, hashtag)

		// A blocked tag is skipped, so one moderation decision does not break onboarding
		if derp.IsForbidden(err) {
			continue
		}

		// The User follows as many tags as they may; the rest are left unfollowed
		if IsTagFollowLimit(err) {
			break
		}

		if err != nil {
			return result, derp.Wrap(err, location, "Following interest hashtag", hashtag)
		}

		result = append(result, tagFollow)
	}

	return result, nil
}

// Unfollow stops the User following a hashtag, as Mastodon's POST /api/v1/tags/:name/unfollow does.
// It is idempotent, and returns the follow it removed, or, for a tag the User did not follow, one
// named by the normalized value, so a caller can answer with the tag's stored spelling either way.
// The NewsItems that only this tag brought are removed, and every other item just loses the tag
// (Mastodon's UnfollowTagService removes the statuses whose only reason was the tag).
func (service *TagFollow) Unfollow(session data.Session, userID primitive.ObjectID, name string) (model.TagFollow, error) {

	const location = "service.TagFollow.Unfollow"

	tagFollow := model.NewTagFollow()
	value, ok := model.NormalizeHashtag(name)

	if !ok {
		return tagFollow, derp.BadRequest(location, "Invalid hashtag", name)
	}

	if err := service.LoadByValue(session, userID, value, &tagFollow); err != nil {

		if derp.IsNotFound(err) {
			tagFollow.UserID = userID
			tagFollow.Name = value
			tagFollow.Value = value
			return tagFollow, nil
		}

		return tagFollow, derp.Wrap(err, location, "Loading TagFollow", value)
	}

	if err := service.hardDelete(session, &tagFollow); err != nil {
		return tagFollow, derp.Wrap(err, location, "Deleting TagFollow", value)
	}

	if _, err := queries.NewsFeedRemoveMatchedTag(session.Context(), session.Collection("NewsFeed"), userID, value, time.Now().UnixMilli()); err != nil {
		return tagFollow, derp.Wrap(err, location, "Removing the tag's items from the newsfeed", value)
	}

	// The User may have been the tag's last follower
	service.publishSync(session, model.RelaySubscriptionKindTag, value)
	return tagFollow, nil
}

// DeleteByUserID removes every hashtag a User follows, and re-checks each tag's relay subscription.
// The User's NewsItems are deleted by the NewsFeed service.
func (service *TagFollow) DeleteByUserID(session data.Session, userID primitive.ObjectID) error {

	const location = "service.TagFollow.DeleteByUserID"

	tagFollows, err := service.QueryByUser(session, userID, exp.All())

	if err != nil {
		return derp.Wrap(err, location, "Querying TagFollows", userID)
	}

	for index := range tagFollows {

		if err := service.hardDelete(session, &tagFollows[index]); err != nil {
			return derp.Wrap(err, location, "Deleting TagFollow", tagFollows[index].TagFollowID)
		}

		service.publishSync(session, model.RelaySubscriptionKindTag, tagFollows[index].Value)
	}

	return nil
}

// errTagFollowLimit is the 422 that a follow past TagFollowMaxPerUser gets (Mastodon answers an
// invalid follow with 422)
func errTagFollowLimit(location string, value string) error {
	return derp.BadRequest(location, "You can follow at most "+strconv.Itoa(TagFollowMaxPerUser)+" hashtags", value, derp.WithCode(http.StatusUnprocessableEntity))
}

// IsTagFollowLimit returns TRUE if the error refused a follow past TagFollowMaxPerUser
func IsTagFollowLimit(err error) bool {
	return derp.ErrorCode(err) == http.StatusUnprocessableEntity
}

// isBlocked returns TRUE if the domain owner has blocked this hashtag (a BLOCKED SearchTag).  This is
// the same list service.SearchTag.NormalizeTags drops tags from.
func (service *TagFollow) isBlocked(session data.Session, value string) (bool, error) {

	searchTag := model.NewSearchTag()

	if err := service.searchTagService.LoadByValue(session, value, &searchTag); err != nil {

		if derp.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	return searchTag.StateID == model.SearchTagStateBlocked, nil
}

// publishSync queues, post-commit, the task that makes a relay subscription match its demand.  The
// signature collapses repeats while one is waiting; the task counts demand when it runs.
func (service *TagFollow) publishSync(session data.Session, kind string, value string) {
	postcommit.Publish(session, service.queue, TaskRelaySubscriptionSync, mapof.Any{
		"hostname": service.hostname,
		"kind":     kind,
		"value":    value,
	}, queue.WithSignature(relaySyncSignature(service.hostname, kind, value)))
}

// publishBackfill queues, post-commit, a backfill of one newly followed tag for one User.  It
// carries no signature, so turbine may run it at once from memory (a signed task always waits for
// the storage poller); only a NEW follow publishes it, and Backfill claims each (User, tag) once a
// day in the database, so following again or a retried task asks nothing twice.
func (service *TagFollow) publishBackfill(session data.Session, userID primitive.ObjectID, value string) {
	postcommit.Publish(session, service.queue, TaskTagBackfill, mapof.Any{
		"hostname": service.hostname,
		"userId":   userID.Hex(),
		"value":    value,
	})
}

// relaySyncSignature names the one sync task that may wait for a relay subscription at a time
func relaySyncSignature(hostname string, kind string, value string) string {
	return TaskRelaySubscriptionSync + ":" + hostname + ":" + kind + ":" + value
}

// hashtagDisplayName returns the spelling of a hashtag to show: as typed, without "#", or the
// normalized value when what was typed is unusable as a label
func hashtagDisplayName(name string, value string) string {

	name = strings.TrimLeft(strings.TrimSpace(name), "#＃")

	if name == "" || len(name) > 256 {
		return value
	}

	return name
}

/******************************************
 * Fan-Out
 ******************************************/

// TagFanOutValues returns the normalized hashtags of a post that may reach tag followers, or nothing
// when the post may not.  Mastodon's rules (FanOutOnWriteService#deliver_to_hashtag_followers!):
// only a post, never a boost or other activity; only one addressed to Public in `to` (an unlisted
// post, with Public only in `cc`, is not); only one whose id is on its author's origin; and only a
// recent one (maxAge), never one dated more than tagFanOutMaxSkew ahead.  The tags are the post's
// OWN Hashtag tags, never the relay actor that delivered it: buzzrelay delivers a post once per
// inbox and names only the first followed tag it matched.
//
// TRAP: asnormalizer fills a missing `published` with the time it normalized the post, so a post
// loaded through the client stack never reaches the IsZero guard; an undated post counts as
// published when this server first fetched it.  That still bounds it: it is offered once (the
// fan-out is signed per post and every NewsItem is idempotent), and only within maxAge of that fetch.
func TagFanOutValues(document streams.Document, now time.Time, maxAge time.Duration) []string {

	if !slices.Contains(tagFanOutObjectTypes, document.Type()) {
		return nil
	}

	if document.ID() == "" {
		return nil
	}

	// RULE: A post shows as its author's, so its id must be on the author's origin.  Without this, a
	// post at https://evil.example/n/1 claiming a well-known author would show as theirs in every
	// follower's feed, slip past a block of its real sender, and dodge the own-post skip.  Mastodon
	// refuses the same mismatch (FetchRemoteStatusService#trustworthy_attribution?).
	if !document.IsSameOrigin(document.AttributedTo().ID()) {
		return nil
	}

	if !isAddressedToPublic(document) {
		return nil
	}

	published := document.Published()

	if published.IsZero() || now.Sub(published) > maxAge || published.Sub(now) > tagFanOutMaxSkew {
		return nil
	}

	names := make([]string, 0)

	for tag := range document.Tag().Range() {
		if tag.Type() == "Hashtag" {
			names = append(names, tag.Name())
		}
	}

	return model.NormalizeHashtags(names...)
}

// isAddressedToPublic returns TRUE if the document's `to` names the Public collection (Mastodon's
// "public" visibility, as distinct from "unlisted", which puts Public in `cc`).
//
// TRAP: every document loaded through the client stack has been through asnormalizer, which drops
// `to` and `cc` and keeps only a `visibility` word ("public", "unlisted", "private", "direct"), so
// that word decides whenever it is present.  Reading `to` alone found no audience on any cached
// post, and nothing reached a tag's followers.
func isAddressedToPublic(document streams.Document) bool {

	if visibility := document.Get("visibility").String(); visibility != "" {
		return visibility == "public"
	}

	for recipient := range document.To().Range() {
		switch recipient.ID() {
		case "https://www.w3.org/ns/activitystreams#Public", "as:Public", "Public":
			return true
		}
	}

	return false
}

// FanOut offers a post to every local User who follows one of its hashtags, applying each User's
// rules, and returns how many NewsItems were created or gained a tag.  With a non-zero onlyUserID it
// offers the post to that User alone (a backfill).  It is idempotent: a User who already has the post
// gains at most the newly matched tags.
func (service *TagFollow) FanOut(session data.Session, document streams.Document, maxAge time.Duration, onlyUserID primitive.ObjectID) (int, error) {

	const location = "service.TagFollow.FanOut"

	values := TagFanOutValues(document, time.Now(), maxAge)

	if len(values) == 0 {
		return 0, nil
	}

	var criteria exp.Expression = exp.In("value", values)

	if !onlyUserID.IsZero() {
		criteria = criteria.AndEqual("userId", onlyUserID)
	}

	tagFollows, err := service.Query(session, criteria, option.Fields("userId", "value"), option.SortAsc("userId"))

	if err != nil {
		return 0, derp.Wrap(err, location, "Querying tag followers", document.ID())
	}

	// Group the matched tags by User, in the post's own tag order
	matched := make(map[primitive.ObjectID][]string)
	userIDs := make([]primitive.ObjectID, 0)

	for _, tagFollow := range tagFollows {

		if _, exists := matched[tagFollow.UserID]; !exists {
			userIDs = append(userIDs, tagFollow.UserID)
		}

		matched[tagFollow.UserID] = append(matched[tagFollow.UserID], tagFollow.Value)
	}

	count := 0

	for _, userID := range userIDs {

		userValues := orderLike(matched[userID], values)
		saved, err := service.followingService.SaveTagNewsItem(session, userID, document, userValues)

		if err != nil {
			return count, derp.Wrap(err, location, "Saving NewsItem", userID, document.ID())
		}

		if saved {
			count++
		}
	}

	return count, nil
}

// orderLike returns the values in the order they appear in reference
func orderLike(values []string, reference []string) []string {

	result := make([]string, 0, len(values))

	for _, item := range reference {
		if slices.Contains(values, item) {
			result = append(result, item)
		}
	}

	return result
}

// PurgeIndirectItems ages out the NewsItems that only a followed hashtag or a saved Collection brought
// (indirectItemRetention), and the backfill ledger rows that no limit counts any more.  It is the one pass over
// those rows: the Collection reader adds no sweep of its own.
func (service *TagFollow) PurgeIndirectItems(session data.Session, now time.Time) (int64, error) {

	const location = "service.TagFollow.PurgeIndirectItems"

	cutoff := now.Add(-indirectItemRetention).UnixMilli()
	purged, err := queries.NewsFeedPurgeIndirectItems(session.Context(), session.Collection("NewsFeed"), cutoff, now.UnixMilli())

	if err != nil {
		return purged, derp.Wrap(err, location, "Purging indirect items")
	}

	if _, err := queries.TagBackfillPurge(session.Context(), service.backfillLedger(session), now.Add(-tagBackfillRepeatWindow).Unix()); err != nil {
		return purged, derp.Wrap(err, location, "Purging backfill ledger")
	}

	return purged, nil
}
