package service

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	querysync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run the followed-hashtag services against the local replica set, wired by hand with
// only the services they call.  They skip when no replica set is reachable.  Nothing here contacts
// a real server: documents come from tagTestClient, and the relay and the backfill servers are
// stubs or httptest servers.

const tagTestHost = "https://local.example.com"

// tagTestClient serves documents from memory, and fails every other load with a 404
type tagTestClient struct {
	lock      sync.Mutex
	documents map[string]mapof.Any
}

func newTagTestClient() *tagTestClient {
	return &tagTestClient{documents: make(map[string]mapof.Any)}
}

func (client *tagTestClient) add(value mapof.Any) streams.Document {
	client.lock.Lock()
	defer client.lock.Unlock()
	client.documents[value.GetString(vocab.PropertyID)] = value
	return streams.NewDocument(value, streams.WithClient(client))
}

func (client *tagTestClient) SetRootClient(streams.Client) {}

func (client *tagTestClient) Load(url string, _ ...any) (streams.Document, error) {

	client.lock.Lock()
	defer client.lock.Unlock()

	if value, ok := client.documents[url]; ok {
		return streams.NewDocument(value, streams.WithClient(client)), nil
	}

	return streams.NilDocument(), derp.NotFound("tagTestClient.Load", "Not found", url)
}

func (client *tagTestClient) Save(streams.Document) error { return nil }

func (client *tagTestClient) Delete(string) error { return nil }

// tagTestHarness holds the services under test, wired to one throwaway database
type tagTestHarness struct {
	server    data.Server
	client    *tagTestClient
	tagFollow *TagFollow
	following *Following
	relay     *RelaySubscription
	relayHost string
	backfill  []string
}

// newTagTestHarness wires TagFollow, Following, and RelaySubscription to a throwaway database with
// their indexes built
func newTagTestHarness(t *testing.T) *tagTestHarness {

	t.Helper()

	database := newDomainTestDatabase(t)
	ctx := context.Background()

	require.NoError(t, querysync.TagFollow(ctx, database))
	require.NoError(t, querysync.RelaySubscription(ctx, database))
	require.NoError(t, querysync.TagBackfill(ctx, database))
	require.NoError(t, querysync.NewsFeed(ctx, database))

	harness := &tagTestHarness{
		server:    mongodb.NewServer(database),
		client:    newTagTestClient(),
		relayHost: "relay.example.com",
	}

	newsFeed := NewNewsFeed()
	newsFeed.folderService = &Folder{}

	rule := NewRule()
	searchTag := NewSearchTag()

	harness.following = &Following{
		newsFeedService: &newsFeed,
		ruleService:     &rule,
		host:            tagTestHost,
		hostname:        "local.example.com",
	}

	harness.tagFollow = &TagFollow{
		followingService: harness.following,
		searchTagService: &searchTag,
		host:             tagTestHost,
		hostname:         "local.example.com",
		backfillHosts:    func() []string { return harness.backfill },
		allowPrivateIPs:  func() bool { return true },
		loadDocument:     harness.load,
	}

	harness.following.tagFollowService = harness.tagFollow

	harness.relay = &RelaySubscription{
		outboxService:    &Outbox{},
		tagFollowService: harness.tagFollow,
		host:             tagTestHost,
		hostname:         "local.example.com",
		actorID:          tagTestHost + "/@application",
		relayHost:        func() string { return harness.relayHost },
		loadDocument:     harness.load,
	}

	return harness
}

// load loads a document from the test client
func (harness *tagTestHarness) load(url string) (streams.Document, error) {
	return harness.client.Load(url)
}

// session returns a session whose context carries a fresh post-commit spool, as a transaction's
// does, so the tests can read exactly which tasks a call queued
func (harness *tagTestHarness) session(t *testing.T) (data.Session, *postcommit.Tasks) {

	t.Helper()

	spool := postcommit.NewTasks()
	session, err := harness.server.Session(postcommit.WithContext(context.Background(), spool))
	require.NoError(t, err)

	return session, spool
}

// plainSession returns a session with no spool, as a GET or a backfill has
func (harness *tagTestHarness) plainSession(t *testing.T) data.Session {

	t.Helper()

	session, err := harness.server.Session(context.Background())
	require.NoError(t, err)

	return session
}

// tasksNamed returns the spooled tasks with the given name
func tasksNamed(tasks []queue.Task, name string) []queue.Task {

	result := make([]queue.Task, 0)

	for _, task := range tasks {
		if task.Name == name {
			result = append(result, task)
		}
	}

	return result
}

// tagPost adds a post to the test client: by author, with hashtags, addressed to `to` and `cc`
func (harness *tagTestHarness) tagPost(id string, author string, published time.Time, to []string, cc []string, hashtags ...string) streams.Document {

	tags := make([]any, 0, len(hashtags))

	for _, hashtag := range hashtags {
		// A plain map, as JSON decodes it
		tags = append(tags, map[string]any{
			vocab.PropertyType: vocab.LinkTypeHashtag,
			vocab.PropertyName: "#" + hashtag,
			vocab.PropertyHref: "https://remote.example.com/tags/" + strings.ToLower(hashtag),
		})
	}

	return harness.client.add(mapof.Any{
		vocab.PropertyID:           id,
		vocab.PropertyType:         vocab.ObjectTypeNote,
		vocab.PropertyAttributedTo: author,
		vocab.PropertyContent:      "A post",
		vocab.PropertyPublished:    published.UTC().Format(time.RFC3339),
		vocab.PropertyTo:           to,
		vocab.PropertyCC:           cc,
		vocab.PropertyTag:          tags,
	})
}

// publicPost adds a recent public post by a remote author
func (harness *tagTestHarness) publicPost(id string, hashtags ...string) streams.Document {
	harness.client.add(mapof.Any{vocab.PropertyID: "https://remote.example.com/@author", vocab.PropertyType: vocab.ActorTypePerson, vocab.PropertyName: "Author"})
	return harness.tagPost(id, "https://remote.example.com/@author", time.Now().Add(-time.Hour), []string{vocab.NamespaceActivityStreamsPublic}, []string{"https://remote.example.com/@author/followers"}, hashtags...)
}

// newsItems returns a User's live NewsItems
func (harness *tagTestHarness) newsItems(t *testing.T, userID primitive.ObjectID) []model.NewsItem {

	t.Helper()

	result := make([]model.NewsItem, 0)
	require.NoError(t, harness.plainSession(t).Collection("NewsFeed").Query(&result, exp.Equal("userId", userID).AndEqual("deleteDate", 0)))

	return result
}

/******************************************
 * Following
 ******************************************/

// TestTagFollow_FollowIsIdempotentAndNormalized follows one tag in three spellings, and gets one row
func TestTagFollow_FollowIsIdempotentAndNormalized(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	first, err := harness.tagFollow.Follow(session, userID, "#Apple")
	require.NoError(t, err)
	require.Equal(t, "apple", first.Value)
	require.Equal(t, "Apple", first.Name)

	for _, name := range []string{"apple", "APPLE", "＃Ａｐｐｌｅ"} {
		again, err := harness.tagFollow.Follow(session, userID, name)
		require.NoError(t, err)
		require.Equal(t, first.TagFollowID, again.TagFollowID, name)
	}

	count, err := harness.tagFollow.Count(session, exp.Equal("userId", userID))
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	following, err := harness.tagFollow.IsFollowing(session, userID, "#APPLE")
	require.NoError(t, err)
	require.True(t, following)

	// Unfollowing is idempotent too, and names the tag as it was followed, or else by its value
	removed, err := harness.tagFollow.Unfollow(session, userID, "＃ＡＰＰＬＥ")
	require.NoError(t, err)
	require.Equal(t, "Apple", removed.Toot(tagTestHost).Name)

	removed, err = harness.tagFollow.Unfollow(session, userID, "#APPLE")
	require.NoError(t, err)
	require.Equal(t, "apple", removed.Toot(tagTestHost).Name)
	require.Equal(t, tagTestHost+"/tags/apple", removed.Toot(tagTestHost).URL)

	_, err = harness.tagFollow.Unfollow(session, userID, "2026")
	require.True(t, derp.IsBadRequest(err))

	following, err = harness.tagFollow.IsFollowing(session, userID, "apple")
	require.NoError(t, err)
	require.False(t, following)
}

// TestTagFollow_FollowRefusesInvalidAndBlocked refuses a name that is not a hashtag (400) and one
// the domain owner blocked (403), and saves neither
func TestTagFollow_FollowRefusesInvalidAndBlocked(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	_, err := harness.tagFollow.Follow(session, userID, "2026")
	require.True(t, derp.IsBadRequest(err))

	blocked := model.NewSearchTag()
	blocked.Name = "Spam"
	blocked.Value = "spam"
	blocked.StateID = model.SearchTagStateBlocked
	require.NoError(t, session.Collection("SearchTag").Save(&blocked, "test setup"))

	_, err = harness.tagFollow.Follow(session, userID, "#SPAM")
	require.True(t, derp.IsForbidden(err))

	count, err := harness.tagFollow.Count(session, exp.Equal("userId", userID))
	require.NoError(t, err)
	require.Zero(t, count)

	// An interest whose tag is blocked is skipped, and the rest still follow
	blocked2 := model.NewSearchTag()
	blocked2.Name = "Essay"
	blocked2.Value = "essay"
	blocked2.StateID = model.SearchTagStateBlocked
	require.NoError(t, session.Collection("SearchTag").Save(&blocked2, "test setup"))

	result, err := harness.tagFollow.FollowInterests(session, userID, "Essays", "Not An Interest")
	require.NoError(t, err)
	require.Len(t, result, 1)
	require.Equal(t, "essays", result[0].Value)
}

// TestTagFollow_FollowStopsAtTheLimit refuses a new tag past TagFollowMaxPerUser with a 422, still
// answers a tag already followed, and lets onboarding finish quietly at the limit
func TestTagFollow_FollowStopsAtTheLimit(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	for index := range TagFollowMaxPerUser {
		_, err := harness.tagFollow.Follow(session, userID, fmt.Sprintf("tag%d", index))
		require.NoError(t, err)
	}

	_, err := harness.tagFollow.Follow(session, userID, "onemore")
	require.Equal(t, http.StatusUnprocessableEntity, derp.ErrorCode(err))
	require.True(t, IsTagFollowLimit(err))

	// A tag already followed is still idempotent at the limit
	_, err = harness.tagFollow.Follow(session, userID, "#TAG0")
	require.NoError(t, err)

	result, err := harness.tagFollow.FollowInterests(session, userID, "Essays", "Design")
	require.NoError(t, err)
	require.Empty(t, result)

	count, err := harness.tagFollow.Count(session, exp.Equal("userId", userID))
	require.NoError(t, err)
	require.Equal(t, int64(TagFollowMaxPerUser), count)

	// Another User is not affected, and an unfollow makes room again
	_, err = harness.tagFollow.Follow(session, primitive.NewObjectID(), "onemore")
	require.NoError(t, err)

	_, err = harness.tagFollow.Unfollow(session, userID, "tag1")
	require.NoError(t, err)

	_, err = harness.tagFollow.Follow(session, userID, "onemore")
	require.NoError(t, err)
}

// TestTagFollow_ConcurrentFollowsMakeOneRow races sixteen follows of one tag for one User, as two
// servers answering a double tap would, and the unique index keeps exactly one row
func TestTagFollow_ConcurrentFollowsMakeOneRow(t *testing.T) {

	harness := newTagTestHarness(t)
	userID := primitive.NewObjectID()

	var waitGroup sync.WaitGroup
	start := make(chan struct{})
	results := make([]model.TagFollow, 16)
	errors := make([]error, 16)

	for index := range 16 {
		waitGroup.Add(1)
		go func(index int) {
			defer waitGroup.Done()
			session, err := harness.server.Session(context.Background())
			if err != nil {
				errors[index] = err
				return
			}
			<-start
			results[index], errors[index] = harness.tagFollow.Follow(session, userID, "Apple")
		}(index)
	}

	close(start)
	waitGroup.Wait()

	for index := range 16 {
		require.NoError(t, errors[index])
		require.Equal(t, results[0].TagFollowID, results[index].TagFollowID)
	}

	count, err := harness.tagFollow.Count(harness.plainSession(t), exp.Equal("userId", userID))
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

// TestTagFollow_FollowQueuesSyncAndBackfillOnce queues the relay sync and the backfill for a new
// follow only, and the relay sync again on unfollow
func TestTagFollow_FollowQueuesSyncAndBackfillOnce(t *testing.T) {

	harness := newTagTestHarness(t)
	userID := primitive.NewObjectID()

	session, spool := harness.session(t)
	_, err := harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)

	tasks := spool.Drain()
	sync := tasksNamed(tasks, TaskRelaySubscriptionSync)
	require.Len(t, sync, 1)
	require.Equal(t, "TAG", sync[0].Arguments.GetString("kind"))
	require.Equal(t, "apple", sync[0].Arguments.GetString("value"))
	require.Equal(t, "RelaySubscription-Sync:local.example.com:TAG:apple", sync[0].Signature)

	backfill := tasksNamed(tasks, TaskTagBackfill)
	require.Len(t, backfill, 1)
	require.Equal(t, userID.Hex(), backfill[0].Arguments.GetString("userId"))
	require.Empty(t, backfill[0].Signature, "an unsigned backfill may run at once")

	// Following again queues nothing
	_, err = harness.tagFollow.Follow(session, userID, "#Apple")
	require.NoError(t, err)
	require.Empty(t, spool.Drain())

	// Unfollowing queues the sync, which will Undo the relay if this was the last follower
	_, err = harness.tagFollow.Unfollow(session, userID, "apple")
	require.NoError(t, err)
	require.Len(t, tasksNamed(spool.Drain(), TaskRelaySubscriptionSync), 1)
}

/******************************************
 * Fan-Out
 ******************************************/

// TestTagFollow_FanOutReachesExactlyTheFollowers offers one post to exactly the Users who follow one
// of its tags, once each, as the author's post with the matched tags
func TestTagFollow_FanOutReachesExactlyTheFollowers(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)

	alice := primitive.NewObjectID() // follows #apple
	bob := primitive.NewObjectID()   // follows #books
	carol := primitive.NewObjectID() // follows both
	dave := primitive.NewObjectID()  // follows #cats

	for userID, tags := range map[primitive.ObjectID][]string{alice: {"apple"}, bob: {"books"}, carol: {"apple", "books"}, dave: {"cats"}} {
		for _, tag := range tags {
			_, err := harness.tagFollow.Follow(session, userID, tag)
			require.NoError(t, err)
		}
	}

	post := harness.publicPost("https://remote.example.com/notes/1", "Apple", "Books")

	count, err := harness.tagFollow.FanOut(session, post, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)
	require.Equal(t, 3, count)

	// A second delivery of the same post (another relay, or a followed source) adds nothing
	count, err = harness.tagFollow.FanOut(session, post, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)
	require.Zero(t, count)

	expected := map[primitive.ObjectID][]string{alice: {"apple"}, bob: {"books"}, carol: {"apple", "books"}}

	for userID, tags := range expected {

		items := harness.newsItems(t, userID)
		require.Len(t, items, 1)

		item := items[0]
		require.Equal(t, "https://remote.example.com/notes/1", item.URL)
		require.Equal(t, model.OriginTypeTag, item.Origin.Type)
		require.Equal(t, "https://remote.example.com/@author", item.Origin.URL, "the post shows as its author's, never as a relay's boost")
		require.Equal(t, "Author", item.Origin.Label)
		require.True(t, item.FollowingID.IsZero(), "no Following exists for a tag")
		require.Equal(t, tags, []string(item.MatchedTags))
		require.Equal(t, model.NewsItemStateUnread, item.StateID)
	}

	require.Empty(t, harness.newsItems(t, dave))
}

// TestTagFollow_FanOutAppliesEachUsersRules drops a post for the follower who blocked its domain,
// muted one of its hashtags, or wrote it, and delivers it to everyone else
func TestTagFollow_FanOutAppliesEachUsersRules(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)

	plain := primitive.NewObjectID()
	blocksDomain := primitive.NewObjectID()
	mutesTag := primitive.NewObjectID()
	author := primitive.NewObjectID()

	for _, userID := range []primitive.ObjectID{plain, blocksDomain, mutesTag, author} {
		_, err := harness.tagFollow.Follow(session, userID, "apple")
		require.NoError(t, err)
	}

	saveRule := func(userID primitive.ObjectID, ruleType string, action string, trigger string) {
		rule := model.NewRule()
		rule.UserID = userID
		rule.Type = ruleType
		rule.Action = action
		rule.Trigger = trigger
		rule.MatchKey = model.RuleMatchKey(ruleType, trigger)
		require.NoError(t, session.Collection("Rule").Save(&rule, "test setup"))
	}

	saveRule(blocksDomain, model.RuleTypeDomain, model.RuleActionBlock, "remote.example.com")
	saveRule(mutesTag, model.RuleTypeTag, model.RuleActionMute, "politics")

	post := harness.publicPost("https://remote.example.com/notes/2", "apple", "politics")

	count, err := harness.tagFollow.FanOut(session, post, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)
	require.Equal(t, 2, count, "the plain follower, and the local author of some other post")

	require.Len(t, harness.newsItems(t, plain), 1)
	require.Empty(t, harness.newsItems(t, blocksDomain))
	require.Empty(t, harness.newsItems(t, mutesTag))

	// A User's own post never comes back through a tag they follow
	own := harness.tagPost("https://local.example.com/notes/3", tagTestHost+"/@"+author.Hex(), time.Now(), []string{vocab.NamespaceActivityStreamsPublic}, nil, "apple")

	count, err = harness.tagFollow.FanOut(session, own, tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)
	require.Equal(t, 3, count, "plain, blocksDomain (a local post), and mutesTag; not the author")
	require.Len(t, harness.newsItems(t, author), 1, "only the remote post")
}

// TestTagFollow_FanOutIgnoresWhatMastodonIgnores offers nothing for a post that is unlisted,
// followers-only, old, dated in the future, a boost, or claims an author on another origin
func TestTagFollow_FanOutIgnoresWhatMastodonIgnores(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	_, err := harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)

	author := "https://remote.example.com/@author"
	public := []string{vocab.NamespaceActivityStreamsPublic}
	followers := []string{author + "/followers"}

	posts := map[string]streams.Document{
		"unlisted":        harness.tagPost("https://remote.example.com/notes/unlisted", author, time.Now(), followers, public, "apple"),
		"followers-only":  harness.tagPost("https://remote.example.com/notes/private", author, time.Now(), followers, nil, "apple"),
		"three days old":  harness.tagPost("https://remote.example.com/notes/old", author, time.Now().Add(-72*time.Hour), public, nil, "apple"),
		"dated next week": harness.tagPost("https://remote.example.com/notes/future", author, time.Now().Add(7*24*time.Hour), public, nil, "apple"),
		"forged author":   harness.tagPost("https://evil.example/n/1", "https://mastodon.social/users/Gargron", time.Now(), public, nil, "apple"),
		"a boost": harness.client.add(mapof.Any{
			vocab.PropertyID:     "https://remote.example.com/announce/1",
			vocab.PropertyType:   vocab.ActivityTypeAnnounce,
			vocab.PropertyActor:  author,
			vocab.PropertyObject: "https://remote.example.com/notes/unlisted",
			vocab.PropertyTo:     public,
		}),
	}

	for name, post := range posts {
		count, err := harness.tagFollow.FanOut(session, post, tagFanOutMaxAge, primitive.NilObjectID)
		require.NoError(t, err, name)
		require.Zero(t, count, name)
	}

	require.Empty(t, harness.newsItems(t, userID))
}

// TestTagFollow_UnfollowRemovesOnlyTheTagsItems removes the items only this tag brought, and keeps
// every item something else brought, or that the User responded to, without the tag
func TestTagFollow_UnfollowRemovesOnlyTheTagsItems(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	for _, tag := range []string{"apple", "books"} {
		_, err := harness.tagFollow.Follow(session, userID, tag)
		require.NoError(t, err)
	}

	onlyApple := harness.publicPost("https://remote.example.com/notes/only-apple", "apple")
	both := harness.publicPost("https://remote.example.com/notes/both", "apple", "books")
	liked := harness.publicPost("https://remote.example.com/notes/liked", "apple")
	followed := harness.publicPost("https://remote.example.com/notes/followed", "apple")

	for _, post := range []streams.Document{onlyApple, both, liked, followed} {
		_, err := harness.tagFollow.FanOut(session, post, tagFanOutMaxAge, primitive.NilObjectID)
		require.NoError(t, err)
	}

	// The User liked one item, and a followed source delivered another
	newsFeed := harness.following.newsFeedService
	item := model.NewNewsItem()
	require.NoError(t, newsFeed.LoadByURL(session, userID, "https://remote.example.com/notes/liked", &item))
	item.Response[vocab.ActivityTypeLike] = primitive.NewObjectID()
	require.NoError(t, newsFeed.Save(session, &item, "test setup"))

	following := model.NewFollowing()
	following.UserID = userID
	following.URL = "https://remote.example.com/@author"
	following.Label = "Author"
	arriving := getNewsItem(userID, followed)
	arriving.FollowingID = following.FollowingID
	arriving.AddReference(following.Origin(model.OriginTypePrimary))
	_, _, err := harness.following.saveUniqueNewsItem(session, arriving)
	require.NoError(t, err)

	// Unfollow #apple
	_, err = harness.tagFollow.Unfollow(session, userID, "#apple")
	require.NoError(t, err)

	remaining := make(map[string]model.NewsItem)
	for _, item := range harness.newsItems(t, userID) {
		remaining[item.URL] = item
	}

	require.NotContains(t, remaining, "https://remote.example.com/notes/only-apple")
	require.Equal(t, []string{"books"}, []string(remaining["https://remote.example.com/notes/both"].MatchedTags))
	require.Empty(t, remaining["https://remote.example.com/notes/liked"].MatchedTags, "kept, because the User liked it")
	require.Contains(t, remaining, "https://remote.example.com/notes/liked")
	require.Equal(t, model.OriginTypePrimary, remaining["https://remote.example.com/notes/followed"].Origin.Type, "a followed source adopted it")
	require.Equal(t, following.FollowingID, remaining["https://remote.example.com/notes/followed"].FollowingID)
	require.Empty(t, remaining["https://remote.example.com/notes/followed"].MatchedTags)
}

// TestTagFollow_PurgeIndirectItems ages out only the old, unanswered items that only a tag brought
func TestTagFollow_PurgeIndirectItems(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	userID := primitive.NewObjectID()

	_, err := harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)

	_, err = harness.tagFollow.FanOut(session, harness.publicPost("https://remote.example.com/notes/1", "apple"), tagFanOutMaxAge, primitive.NilObjectID)
	require.NoError(t, err)

	// Nothing is old enough yet
	purged, err := harness.tagFollow.PurgeIndirectItems(session, time.Now())
	require.NoError(t, err)
	require.Zero(t, purged)

	// Fifteen days on, it goes
	purged, err = harness.tagFollow.PurgeIndirectItems(session, time.Now().Add(15*24*time.Hour))
	require.NoError(t, err)
	require.Equal(t, int64(1), purged)
	require.Empty(t, harness.newsItems(t, userID))
}

/******************************************
 * Backfill
 ******************************************/

// TestTagFollow_BackfillOffersOnlyToTheFollower reads stand-in tag timelines and offers their recent
// public, original posts to the User who just followed the tag, and to nobody else
func TestTagFollow_BackfillOffersOnlyToTheFollower(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)

	newFollower := primitive.NewObjectID()
	oldFollower := primitive.NewObjectID()

	for _, userID := range []primitive.ObjectID{newFollower, oldFollower} {
		_, err := harness.tagFollow.Follow(session, userID, "apple")
		require.NoError(t, err)
	}

	harness.publicPost("https://remote.example.com/notes/fresh", "apple")
	harness.publicPost("https://remote.example.com/notes/boosted", "apple")
	recent := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339)

	timeline := `[
		{"uri":"https://remote.example.com/notes/fresh","visibility":"public","created_at":"` + recent + `","reblog":null},
		{"uri":"https://remote.example.com/notes/fresh","visibility":"public","created_at":"` + recent + `","reblog":null},
		{"uri":"https://remote.example.com/notes/boost","visibility":"public","created_at":"` + recent + `","reblog":{"uri":"https://remote.example.com/notes/boosted"}},
		{"uri":"https://remote.example.com/notes/missing","visibility":"public","created_at":"` + recent + `","reblog":null},
		{"uri":"https://remote.example.com/notes/unlisted","visibility":"unlisted","created_at":"` + recent + `","reblog":null}
	]`

	requested := make(chan string, 4)

	stub := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		requested <- request.URL.String()
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(timeline))
	}))

	defer stub.Close()

	harness.backfill = []string{strings.TrimPrefix(stub.URL, "http://")}

	count, err := harness.tagFollow.Backfill(session, newFollower, "apple")
	require.NoError(t, err)
	require.Equal(t, 1, count)

	require.Equal(t, "/api/v1/timelines/tag/apple?limit=20", <-requested)
	require.Len(t, harness.newsItems(t, newFollower), 1)
	require.Empty(t, harness.newsItems(t, oldFollower), "a backfill is for the new follower alone")

	// A User who unfollowed before the backfill ran gets nothing
	_, err = harness.tagFollow.Unfollow(session, oldFollower, "apple")
	require.NoError(t, err)

	count, err = harness.tagFollow.Backfill(session, oldFollower, "apple")
	require.NoError(t, err)
	require.Zero(t, count)
}

// TestTagFollow_BackfillIsBounded backfills one tag once a day per User, stops a User past their daily
// quota, and answers 429 once the domain has started its quota for the window
func TestTagFollow_BackfillIsBounded(t *testing.T) {

	harness := newTagTestHarness(t)
	session := harness.plainSession(t)
	ledger := session.Collection("TagBackfill")

	requests := 0
	var lock sync.Mutex

	stub := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		lock.Lock()
		requests++
		lock.Unlock()
		response.Header().Set("Content-Type", "application/json")
		_, _ = response.Write([]byte(`[]`))
	}))

	defer stub.Close()

	harness.backfill = []string{strings.TrimPrefix(stub.URL, "http://")}

	requestCount := func() int {
		lock.Lock()
		defer lock.Unlock()
		return requests
	}

	userID := primitive.NewObjectID()
	_, err := harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)

	// The first backfill asks; following again within the day (or a retried task) does not
	_, err = harness.tagFollow.Backfill(session, userID, "apple")
	require.NoError(t, err)
	require.Equal(t, 1, requestCount())

	_, err = harness.tagFollow.Unfollow(session, userID, "apple")
	require.NoError(t, err)
	_, err = harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)

	_, err = harness.tagFollow.Backfill(session, userID, "apple")
	require.NoError(t, err)
	require.Equal(t, 1, requestCount(), "the same tag backfills once a day")

	// A day later it may ask again
	_, err = queries.TagBackfillPurge(context.Background(), ledger, time.Now().Add(time.Second).Unix())
	require.NoError(t, err)

	_, err = harness.tagFollow.Backfill(session, userID, "apple")
	require.NoError(t, err)
	require.Equal(t, 2, requestCount())

	// A User whose daily quota is spent gets no more backfills
	busyUser := primitive.NewObjectID()
	_, err = harness.tagFollow.Follow(session, busyUser, "pear")
	require.NoError(t, err)

	old := time.Now().Add(-time.Hour).Unix()

	for index := range tagBackfillMaxPerUser {
		claimed, err := queries.TagBackfillClaim(context.Background(), ledger, busyUser, fmt.Sprintf("tag%d", index), old, old-1)
		require.NoError(t, err)
		require.True(t, claimed)
	}

	_, err = harness.tagFollow.Backfill(session, busyUser, "pear")
	require.NoError(t, err)
	require.Equal(t, 2, requestCount(), "a User past their daily quota")

	// The whole domain past its quota for the window: a 429, and nothing asked
	for index := range tagBackfillMaxPerDomainWindow {
		claimed, err := queries.TagBackfillClaim(context.Background(), ledger, primitive.NewObjectID(), "busy", time.Now().Unix(), 0)
		require.NoError(t, err, index)
		require.True(t, claimed)
	}

	newUser := primitive.NewObjectID()
	_, err = harness.tagFollow.Follow(session, newUser, "plum")
	require.NoError(t, err)

	_, err = harness.tagFollow.Backfill(session, newUser, "plum")
	isTooMany, _ := derp.IsTooManyRequests(err)
	require.True(t, isTooMany)
	require.Equal(t, 2, requestCount())
}

// TestTagBackfillClaim_ConcurrentClaimsWinOnce races sixteen claims of one (User, tag), as servers
// running the same backfill at once would, and exactly one wins
func TestTagBackfillClaim_ConcurrentClaimsWinOnce(t *testing.T) {

	harness := newTagTestHarness(t)
	userID := primitive.NewObjectID()
	now := time.Now().Unix()

	var waitGroup sync.WaitGroup
	start := make(chan struct{})
	wins := make([]bool, 16)
	errs := make([]error, 16)

	for index := range 16 {
		waitGroup.Add(1)
		go func(index int) {
			defer waitGroup.Done()
			session, err := harness.server.Session(context.Background())
			if err != nil {
				errs[index] = err
				return
			}
			<-start
			wins[index], errs[index] = queries.TagBackfillClaim(context.Background(), session.Collection("TagBackfill"), userID, "apple", now, now-86400)
		}(index)
	}

	close(start)
	waitGroup.Wait()

	count := 0

	for index := range 16 {
		require.NoError(t, errs[index])
		if wins[index] {
			count++
		}
	}

	require.Equal(t, 1, count)
}

/******************************************
 * Relay Subscriptions
 ******************************************/

// relayActor adds a stand-in buzzrelay actor for a tag, whose GET answers with its canonical id
func (harness *tagTestHarness) relayActor(value string, canonical string) {
	requested := RelayActorURL(harness.relayHost, model.RelaySubscriptionKindTag, value)
	harness.client.add(mapof.Any{vocab.PropertyID: canonical, vocab.PropertyType: vocab.ActorTypeService, vocab.PropertyInbox: canonical})
	harness.client.lock.Lock()
	harness.client.documents[requested] = harness.client.documents[canonical]
	harness.client.lock.Unlock()
}

// loadSubscription loads the one subscription for a tag on the harness relay
func (harness *tagTestHarness) loadSubscription(t *testing.T, value string) model.RelaySubscription {
	t.Helper()
	result := model.NewRelaySubscription()
	require.NoError(t, harness.relay.LoadByKey(harness.plainSession(t), harness.relayHost, model.RelaySubscriptionKindTag, value, &result))
	return result
}

// sentActivities returns the activities spooled for delivery, of one type
func sentActivities(tasks []queue.Task, activityType string) []mapof.Any {

	result := make([]mapof.Any, 0)

	for _, task := range tasksNamed(tasks, "Outbox:SendToAllRecipients") {
		if task.Arguments.GetString(vocab.PropertyType) == activityType {
			result = append(result, task.Arguments)
		}
	}

	return result
}

// TestRelaySubscription_DemandTransitions follows the relay when a tag gets its first follower,
// sends nothing more while it has any, and Undoes when the last one leaves, each exactly once
func TestRelaySubscription_DemandTransitions(t *testing.T) {

	harness := newTagTestHarness(t)
	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()

	// TRAP: buzzrelay matches only the id its own GET returns, so the Follow names that id, not
	// the address we asked for
	canonical := "https://relay.example.com/tag/apple-canonical"
	harness.relayActor("apple", canonical)

	session, spool := harness.session(t)

	// 0 -> 1: one Follow, to the canonical id, from the @application actor
	_, err := harness.tagFollow.Follow(session, alice, "apple")
	require.NoError(t, err)
	spool.Drain()

	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))

	follows := sentActivities(spool.Drain(), vocab.ActivityTypeFollow)
	require.Len(t, follows, 1)
	require.Equal(t, tagTestHost+"/@application", follows[0].GetString(vocab.PropertyActor))
	require.Equal(t, canonical, follows[0].GetString(vocab.PropertyObject))

	subscription := harness.loadSubscription(t, "apple")
	require.Equal(t, model.RelaySubscriptionStatePending, subscription.StateID)
	require.Equal(t, follows[0].GetString(vocab.PropertyID), subscription.FollowActivityID)

	// 1 -> 2: nothing more is sent, while the Follow waits for its Accept
	_, err = harness.tagFollow.Follow(session, bob, "apple")
	require.NoError(t, err)
	spool.Drain()

	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	require.Empty(t, sentActivities(spool.Drain(), vocab.ActivityTypeFollow))

	// An Accept signed by another actor, or naming another Follow, changes nothing
	accept := func(actor string, followID string) streams.Document {
		return streams.NewDocument(mapof.Any{
			vocab.PropertyType:   vocab.ActivityTypeAccept,
			vocab.PropertyActor:  actor,
			vocab.PropertyObject: mapof.Any{vocab.PropertyID: followID, vocab.PropertyType: vocab.ActivityTypeFollow},
		})
	}

	require.NoError(t, harness.relay.ReceiveAccept(session, accept("https://relay.example.com/tag/other", subscription.FollowActivityID)))
	require.NoError(t, harness.relay.ReceiveAccept(session, accept(canonical, "https://local.example.com/@application/relay/old")))
	require.Equal(t, model.RelaySubscriptionStatePending, harness.loadSubscription(t, "apple").StateID)

	// The relay's own Accept of our Follow activates it
	require.NoError(t, harness.relay.ReceiveAccept(session, accept(canonical, subscription.FollowActivityID)))
	require.Equal(t, model.RelaySubscriptionStateActive, harness.loadSubscription(t, "apple").StateID)

	// 2 -> 1: still wanted, nothing sent
	_, err = harness.tagFollow.Unfollow(session, alice, "apple")
	require.NoError(t, err)
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	require.Empty(t, sentActivities(spool.Drain(), vocab.ActivityTypeUndo))

	// 1 -> 0: one Undo of our Follow, addressed to the relay actor
	_, err = harness.tagFollow.Unfollow(session, bob, "apple")
	require.NoError(t, err)
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))

	undos := sentActivities(spool.Drain(), vocab.ActivityTypeUndo)
	require.Len(t, undos, 1)
	require.Equal(t, []string{canonical}, undos[0][vocab.PropertyTo])

	undone, _ := undos[0][vocab.PropertyObject].(mapof.Any)
	require.Equal(t, subscription.FollowActivityID, undone.GetString(vocab.PropertyID))
	require.Equal(t, canonical, undone.GetString(vocab.PropertyObject))
	require.Equal(t, model.RelaySubscriptionStateInactive, harness.loadSubscription(t, "apple").StateID)

	// Syncing again sends nothing, and a late Accept cannot revive it
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	require.Empty(t, spool.Drain())
	require.NoError(t, harness.relay.ReceiveAccept(session, accept(canonical, subscription.FollowActivityID)))
	require.Equal(t, model.RelaySubscriptionStateInactive, harness.loadSubscription(t, "apple").StateID)

	// A new first follower starts a new Follow cycle, with a new id
	_, err = harness.tagFollow.Follow(session, alice, "apple")
	require.NoError(t, err)
	spool.Drain()
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))

	follows = sentActivities(spool.Drain(), vocab.ActivityTypeFollow)
	require.Len(t, follows, 1)
	require.NotEqual(t, subscription.FollowActivityID, follows[0].GetString(vocab.PropertyID))
}

// TestRelaySubscription_RefusesAnActorOnAnotherHost will not follow an actor that the relay's GET
// places on some other server
func TestRelaySubscription_RefusesAnActorOnAnotherHost(t *testing.T) {

	harness := newTagTestHarness(t)
	harness.relayActor("apple", "https://elsewhere.example.com/tag/apple")

	session, spool := harness.session(t)

	_, err := harness.tagFollow.Follow(session, primitive.NewObjectID(), "apple")
	require.NoError(t, err)
	spool.Drain()

	require.Error(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	require.Empty(t, sentActivities(spool.Drain(), vocab.ActivityTypeFollow))
}

// TestRelaySubscription_DisabledRelaySendsNothing follows nothing when the domain switched the relay off
func TestRelaySubscription_DisabledRelaySendsNothing(t *testing.T) {

	harness := newTagTestHarness(t)
	harness.relayHost = ""

	session, spool := harness.session(t)

	_, err := harness.tagFollow.Follow(session, primitive.NewObjectID(), "apple")
	require.NoError(t, err)
	spool.Drain()

	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	require.Empty(t, spool.Drain())
}

// TestRelaySubscription_AnnounceQueuesOneFanOut answers a subscribed relay's Announce by queueing the
// fan-out of its post, never by fetching it, and ignores an Announce from any other actor
func TestRelaySubscription_AnnounceQueuesOneFanOut(t *testing.T) {

	harness := newTagTestHarness(t)
	harness.relayActor("apple", "https://relay.example.com/tag/apple")

	session, spool := harness.session(t)

	_, err := harness.tagFollow.Follow(session, primitive.NewObjectID(), "apple")
	require.NoError(t, err)
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	spool.Drain()

	announce := func(actor string) streams.Document {
		return streams.NewDocument(mapof.Any{
			vocab.PropertyID:     "https://relay.example.com/announce/1",
			vocab.PropertyType:   vocab.ActivityTypeAnnounce,
			vocab.PropertyActor:  actor,
			vocab.PropertyObject: "https://remote.example.com/notes/1",
			vocab.PropertyTo:     []string{vocab.NamespaceActivityStreamsPublic},
		})
	}

	// From an actor nobody subscribed to: nothing
	require.NoError(t, harness.relay.ReceiveAnnounce(session, announce("https://relay.example.com/tag/other")))
	require.Empty(t, spool.Drain())

	// From the subscribed actor: one fan-out task, signed by the post, and the PENDING
	// subscription (whose Accept was lost) is proven ACTIVE
	require.NoError(t, harness.relay.ReceiveAnnounce(session, announce("https://relay.example.com/tag/apple")))

	fanOut := tasksNamed(spool.Drain(), TaskTagFanOut)
	require.Len(t, fanOut, 1)
	require.Equal(t, "https://remote.example.com/notes/1", fanOut[0].Arguments.GetString("url"))
	require.Equal(t, "TagFollow-FanOut:local.example.com:https://remote.example.com/notes/1", fanOut[0].Signature)
	require.Equal(t, model.RelaySubscriptionStateActive, harness.loadSubscription(t, "apple").StateID)
}

// TestRelaySubscription_Sweep re-sends a Follow whose Accept never came (same id, within the window),
// Undoes a subscription nobody follows and one on a relay the domain left, and queues a sync for a
// followed tag with no subscription, and for one whose Follow went unanswered past its window, whose
// sync then starts a fresh Follow cycle
func TestRelaySubscription_Sweep(t *testing.T) {

	harness := newTagTestHarness(t)
	session, spool := harness.session(t)
	now := time.Now().Unix()

	save := func(relayHost string, value string, stateID string, lastSent int64, firstSent int64) model.RelaySubscription {
		subscription := model.NewRelaySubscription()
		subscription.RelayHost = relayHost
		subscription.Kind = model.RelaySubscriptionKindTag
		subscription.Value = value
		subscription.RelayActorID = "https://" + relayHost + "/tag/" + value
		subscription.FollowActivityID = tagTestHost + "/@application/relay/" + value
		subscription.StateID = stateID
		subscription.LastSentDate = lastSent
		subscription.FirstSentDate = firstSent
		require.NoError(t, harness.relay.Save(session, &subscription, "test setup"))
		return subscription
	}

	userID := primitive.NewObjectID()

	for _, tag := range []string{"waiting", "recent", "stale", "moved", "uncovered"} {
		_, err := harness.tagFollow.Follow(session, userID, tag)
		require.NoError(t, err)
	}

	spool.Drain()

	save("relay.example.com", "waiting", model.RelaySubscriptionStatePending, now-2*3600, now-86400) // re-send
	save("relay.example.com", "recent", model.RelaySubscriptionStatePending, now-60, now-60)         // too soon
	save("relay.example.com", "stale", model.RelaySubscriptionStatePending, now-2*3600, now-8*86400) // past the window
	save("relay.example.com", "orphan", model.RelaySubscriptionStateActive, now-86400, now-86400)    // nobody follows
	save("old-relay.example.com", "moved", model.RelaySubscriptionStateActive, now-86400, now-86400) // old relay

	require.NoError(t, harness.relay.Sweep(session))

	tasks := spool.Drain()

	follows := sentActivities(tasks, vocab.ActivityTypeFollow)
	require.Len(t, follows, 1)
	require.Equal(t, tagTestHost+"/@application/relay/waiting", follows[0].GetString(vocab.PropertyID), "the same Follow, so its Accept still matches")

	undos := sentActivities(tasks, vocab.ActivityTypeUndo)
	require.Len(t, undos, 2)

	syncs := make([]string, 0)
	for _, task := range tasksNamed(tasks, TaskRelaySubscriptionSync) {
		syncs = append(syncs, task.Arguments.GetString("value"))
	}

	require.ElementsMatch(t, []string{"moved", "stale", "uncovered"}, syncs, "a followed tag with no live subscription on this relay gets a sync")
	require.Equal(t, model.RelaySubscriptionStateInactive, harness.loadSubscription(t, "orphan").StateID)

	// The stale tag's sync sends a new Follow, with a new id and a new window
	harness.relayActor("stale", "https://relay.example.com/tag/stale")
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "stale"))

	follows = sentActivities(spool.Drain(), vocab.ActivityTypeFollow)
	require.Len(t, follows, 1)
	require.NotEqual(t, tagTestHost+"/@application/relay/stale", follows[0].GetString(vocab.PropertyID))

	stale := harness.loadSubscription(t, "stale")
	require.Equal(t, model.RelaySubscriptionStatePending, stale.StateID)
	require.Equal(t, follows[0].GetString(vocab.PropertyID), stale.FollowActivityID)
	require.GreaterOrEqual(t, stale.FirstSentDate, now)

	// ...and the next sweep, within the new window, leaves it alone
	require.NoError(t, harness.relay.Sweep(session))

	for _, task := range tasksNamed(spool.Drain(), TaskRelaySubscriptionSync) {
		require.NotEqual(t, "stale", task.Arguments.GetString("value"))
	}
}

// TestRelaySubscription_AnnounceResendsALostUndo sends the Undo again when a relay keeps delivering
// through a subscription this domain ended, and no more than once a day
func TestRelaySubscription_AnnounceResendsALostUndo(t *testing.T) {

	harness := newTagTestHarness(t)
	session, spool := harness.session(t)
	canonical := "https://relay.example.com/tag/apple"
	harness.relayActor("apple", canonical)

	userID := primitive.NewObjectID()
	_, err := harness.tagFollow.Follow(session, userID, "apple")
	require.NoError(t, err)
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))

	_, err = harness.tagFollow.Unfollow(session, userID, "apple")
	require.NoError(t, err)
	require.NoError(t, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple"))
	require.Len(t, sentActivities(spool.Drain(), vocab.ActivityTypeUndo), 1)

	announce := streams.NewDocument(mapof.Any{
		vocab.PropertyID:     "https://relay.example.com/announce/1",
		vocab.PropertyType:   vocab.ActivityTypeAnnounce,
		vocab.PropertyActor:  canonical,
		vocab.PropertyObject: "https://remote.example.com/notes/1",
	})

	// Moments after the Undo, a delivery already in flight sends nothing more
	require.NoError(t, harness.relay.ReceiveAnnounce(session, announce))
	require.Empty(t, spool.Drain())

	// A day later the relay is still delivering, so the Undo was lost: send it once more
	subscription := harness.loadSubscription(t, "apple")
	subscription.LastSentDate -= relayUndoResendInterval
	require.NoError(t, harness.relay.Save(session, &subscription, "test setup"))

	require.NoError(t, harness.relay.ReceiveAnnounce(session, announce))

	tasks := spool.Drain()
	require.Empty(t, tasksNamed(tasks, TaskTagFanOut), "an unwanted delivery is never fanned out")

	undos := sentActivities(tasks, vocab.ActivityTypeUndo)
	require.Len(t, undos, 1)
	require.Equal(t, []string{canonical}, undos[0][vocab.PropertyTo])
	require.Equal(t, model.RelaySubscriptionStateInactive, harness.loadSubscription(t, "apple").StateID)

	// ...and not again on the next delivery
	require.NoError(t, harness.relay.ReceiveAnnounce(session, announce))
	require.Empty(t, spool.Drain())
}

// TestRelaySubscription_ConcurrentSyncsKeepANewFollower interleaves two syncs of one tag in two
// transactions, as two servers would: S1 counts no demand on a snapshot taken before a new follow
// commits, and S2 runs after that commit and finds the subscription still ACTIVE.  S2's write makes
// S1's Undo a write conflict, so the driver runs S1 again, it counts the follower, and the
// subscription stays ACTIVE with no Undo sent.
func TestRelaySubscription_ConcurrentSyncsKeepANewFollower(t *testing.T) {

	harness := newTagTestHarness(t)
	canonical := "https://relay.example.com/tag/apple"
	harness.relayActor("apple", canonical)

	// One follower, an accepted subscription, and then that follower leaves
	setup, setupSpool := harness.session(t)
	alice := primitive.NewObjectID()
	_, err := harness.tagFollow.Follow(setup, alice, "apple")
	require.NoError(t, err)
	require.NoError(t, harness.relay.Sync(setup, model.RelaySubscriptionKindTag, "apple"))

	subscription := harness.loadSubscription(t, "apple")
	subscription.StateID = model.RelaySubscriptionStateActive
	require.NoError(t, harness.relay.Save(setup, &subscription, "test setup"))

	_, err = harness.tagFollow.Unfollow(setup, alice, "apple")
	require.NoError(t, err)
	setupSpool.Drain()

	snapshotTaken := make(chan struct{})
	release := make(chan struct{})
	s1Spool := postcommit.NewTasks()
	s1Done := make(chan error, 1)
	attempts := 0

	go func() {
		_, err := harness.server.WithTransaction(postcommit.WithContext(context.Background(), s1Spool), func(session data.Session) (any, error) {

			s1Spool.Reset()
			attempts++

			// The first attempt takes its snapshot before the new follow commits, and waits
			if attempts == 1 {
				demand, err := harness.relay.demand(session, model.RelaySubscriptionKindTag, "apple")
				close(snapshotTaken)
				<-release

				if (err != nil) || (demand != 0) {
					return nil, derp.Internal("test", "First attempt saw demand", demand, err)
				}
			}

			return nil, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple")
		})
		s1Done <- err
	}()

	<-snapshotTaken

	// A new follower commits, and S2 syncs and commits while S1 is still open
	bob := primitive.NewObjectID()
	_, err = harness.tagFollow.Follow(harness.plainSession(t), bob, "apple")
	require.NoError(t, err)

	s2Spool := postcommit.NewTasks()
	_, err = harness.server.WithTransaction(postcommit.WithContext(context.Background(), s2Spool), func(session data.Session) (any, error) {
		s2Spool.Reset()
		return nil, harness.relay.Sync(session, model.RelaySubscriptionKindTag, "apple")
	})
	require.NoError(t, err)
	require.Empty(t, sentActivities(s2Spool.Drain(), vocab.ActivityTypeFollow), "S2 found the subscription ACTIVE")

	close(release)
	require.NoError(t, <-s1Done)

	require.Greater(t, attempts, 1, "S1's first attempt must lose to S2's write")
	require.Empty(t, sentActivities(s1Spool.Drain(), vocab.ActivityTypeUndo), "the winning attempt counted the new follower")
	require.Equal(t, model.RelaySubscriptionStateActive, harness.loadSubscription(t, "apple").StateID)
}

// TestFollowing_OffersReceivedPostsToTagFollowers queues a fan-out for a post that a followed source
// delivered, only when some local User follows one of its hashtags, and never for a boost
func TestFollowing_OffersReceivedPostsToTagFollowers(t *testing.T) {

	harness := newTagTestHarness(t)
	session, spool := harness.session(t)

	harness.publicPost("https://remote.example.com/notes/1", "apple")

	create := streams.NewDocument(map[string]any{
		vocab.PropertyID:     "https://remote.example.com/notes/1/activity",
		vocab.PropertyType:   vocab.ActivityTypeCreate,
		vocab.PropertyActor:  "https://remote.example.com/@author",
		vocab.PropertyObject: "https://remote.example.com/notes/1",
	}, streams.WithClient(harness.client))

	// Nobody follows #apple yet
	require.NoError(t, harness.following.offerToTagFollowers(session, create))
	require.Empty(t, spool.Drain())

	_, err := harness.tagFollow.Follow(session, primitive.NewObjectID(), "apple")
	require.NoError(t, err)
	spool.Drain()

	require.NoError(t, harness.following.offerToTagFollowers(session, create))

	fanOut := tasksNamed(spool.Drain(), TaskTagFanOut)
	require.Len(t, fanOut, 1)
	require.Equal(t, "https://remote.example.com/notes/1", fanOut[0].Arguments.GetString("url"))

	// A boost of the same post is not offered
	announce := streams.NewDocument(map[string]any{
		vocab.PropertyType:   vocab.ActivityTypeAnnounce,
		vocab.PropertyActor:  "https://remote.example.com/@booster",
		vocab.PropertyObject: "https://remote.example.com/notes/1",
	}, streams.WithClient(harness.client))

	require.NoError(t, harness.following.offerToTagFollowers(session, announce))
	require.Empty(t, spool.Drain())
}
