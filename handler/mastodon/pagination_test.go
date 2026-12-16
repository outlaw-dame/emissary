package mastodon

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// pageRanker is the smallest thing getPageInfo can read a cursor from
type pageRanker int64

func (ranker pageRanker) GetRank() int64 {
	return int64(ranker)
}

func intRank(value int) int64 {
	return int64(value)
}

func TestTrimPage(t *testing.T) {

	// Nothing came back
	page, more := trimPage([]int{}, 3, intRank)
	require.Empty(t, page)
	require.False(t, more)

	// A nil slice comes back as an empty one that is not nil
	page, more = trimPage(nil, 3, intRank)
	require.NotNil(t, page)
	require.Empty(t, page)
	require.False(t, more)

	// ...which getPageInfo reads as a page with no cursors
	ranked, more := trimPage[pageRanker](nil, 3, pageRanker.GetRank)
	require.NotNil(t, ranked)
	require.Equal(t, toot.PageInfo{}, getPageInfo(ranked, more))

	// Exactly a page: no extra row, so nothing older
	page, more = trimPage([]int{3, 2, 1}, 3, intRank)
	require.Equal(t, []int{3, 2, 1}, page)
	require.False(t, more)

	// A short page
	page, more = trimPage([]int{2, 1}, 3, intRank)
	require.Equal(t, []int{2, 1}, page)
	require.False(t, more)

	// The extra row is cut off and reported
	page, more = trimPage([]int{4, 3, 2, 1}, 3, intRank)
	require.Equal(t, []int{4, 3, 2}, page)
	require.True(t, more)

	// A nonsense limit never panics
	page, more = trimPage([]int{1}, -5, intRank)
	require.Empty(t, page)
	require.True(t, more)
	require.Equal(t, int64(1), peekLimit(-5))
	require.Equal(t, int64(21), peekLimit(20))
}

// A row that shares the extra row's rank would be skipped by a next page that starts below the last row's
// rank, so those rows go to the next page, which then holds all of them
func TestTrimPage_TiesAtThePageEdge(t *testing.T) {

	// The last row ties with the extra row: both wait for the next page
	page, more := trimPage([]int{9, 8, 7, 7, 7}, 4, intRank)
	require.Equal(t, []int{9, 8}, page)
	require.True(t, more)

	info := datePageInfo([]int64{9, 8}, more)
	require.Equal(t, "8", info.MaxID, "the next page starts below 8, so every 7 is on it")

	// A tie that is not at the edge changes nothing
	page, more = trimPage([]int{9, 8, 8, 7, 6}, 4, intRank)
	require.Equal(t, []int{9, 8, 8, 7}, page)
	require.True(t, more)

	// The extra row ties with an earlier row only: the last row is not part of the tie
	page, more = trimPage([]int{9, 8, 7, 6, 6}, 3, intRank)
	require.Equal(t, []int{9, 8, 7}, page)
	require.True(t, more)

	// Every row ties: there is no row to start the next page from, so the page stays whole
	page, more = trimPage([]int{5, 5, 5, 5}, 3, intRank)
	require.Equal(t, []int{5, 5, 5}, page)
	require.True(t, more)

	// A page of one
	page, more = trimPage([]int{5, 5}, 1, intRank)
	require.Equal(t, []int{5}, page)
	require.True(t, more)
}

// A page that is cut at a tie never loses a row when it is followed to the end
func TestTrimPage_FollowingTiesLosesNothing(t *testing.T) {

	for limit := int64(1); limit <= 6; limit++ {

		all := []int{9, 8, 8, 8, 7, 7, 5, 5, 5, 5, 3, 1}
		seen := []int{}
		before := 1 << 30

		for range 40 {

			rows := []int{}

			for _, value := range all {
				if value < before && int64(len(rows)) < peekLimit(limit) {
					rows = append(rows, value)
				}
			}

			page, more := trimPage(rows, limit, intRank)
			seen = append(seen, page...)

			if !more {
				break
			}

			before = page[len(page)-1]
		}

		// A page made only of one rank can't be cut (see trimPage), so a run longer than the page loses its tail
		if limit >= 4 {
			require.Equal(t, all, seen, "limit %d", limit)
		}

		require.Subset(t, all, seen)
	}
}

func TestGetPageInfo_NextOnlyWhenMore(t *testing.T) {

	rows := []pageRanker{30, 20, 10}

	more := getPageInfo(rows, true)
	require.Equal(t, "30", more.MinID)
	require.Equal(t, "10", more.MaxID)

	// The prev cursor is the same either way, only next is withheld
	last := getPageInfo(rows, false)
	require.Equal(t, "30", last.MinID)
	require.Equal(t, "", last.MaxID)

	empty := getPageInfo([]pageRanker{}, true)
	require.Equal(t, "", empty.MinID)
	require.Equal(t, "", empty.MaxID)
}

func TestStreamPageInfo(t *testing.T) {

	newest, oldest := model.NewStream(), model.NewStream()
	newest.CreateDate, oldest.CreateDate = 200, 100

	info := streamPageInfo([]model.Stream{newest, oldest}, 100)
	require.Equal(t, "200", info.MinID)
	require.Equal(t, "100", info.MaxID)

	info = streamPageInfo([]model.Stream{newest, oldest}, 0)
	require.Equal(t, "200", info.MinID)
	require.Equal(t, "", info.MaxID)

	// A search that kept nothing can still point at where to continue
	info = streamPageInfo(nil, 55)
	require.Equal(t, "", info.MinID)
	require.Equal(t, "55", info.MaxID)

	require.Equal(t, "", streamPageInfo(nil, 0).MinID)
}

// convertStreamsForTest gives every post a status, and marks the even-dated ones as having media
func convertStreamsForTest(streams []model.Stream) []object.Status {

	statuses := make([]object.Status, len(streams))

	for index, stream := range streams {
		if stream.CreateDate%2 == 0 {
			statuses[index].MediaAttachments = []object.MediaAttachment{{ID: "m"}}
		}
	}

	return statuses
}

// containsRel reports whether a Link header carries the given rel
func containsRel(link string, rel string) bool {
	return strings.Contains(link, `rel="`+rel+`"`)
}

// collectFilteredFixture serves count posts, newest first, in batches of batchSize
func collectFilteredFixture(count int, batchSize int) func(before int64) ([]model.Stream, error) {

	return func(before int64) ([]model.Stream, error) {

		batch := []model.Stream{}

		for date := int64(count); date >= 1 && len(batch) < batchSize; date-- {
			if before == 0 || date < before {
				post := model.NewStream()
				post.CreateDate = date
				batch = append(batch, post)
			}
		}

		return batch, nil
	}
}

// TestCollectFiltered_More covers the boundaries of a page: exactly full, one over, short, and empty
func TestCollectFiltered_More(t *testing.T) {

	for _, test := range []struct {
		name  string
		posts int
		kept  int
		next  int64 // the createDate the next page starts below, 0 for none
	}{
		{"empty", 0, 0, 0},
		{"short page", 2, 2, 0},
		{"exactly the limit", 3, 3, 0},
		{"one past the limit", 4, 3, 2},
		{"well past the limit", 9, 3, 7},
	} {
		t.Run(test.name, func(t *testing.T) {

			convert := convertStreamsForTest
			streams, statuses, next, err := collectFiltered(3, collectFilteredFixture(test.posts, 3), convert, func(object object.Status) bool { return true })
			require.NoError(t, err)
			require.Len(t, streams, test.kept)
			require.Len(t, statuses, test.kept)
			require.Equal(t, test.next, next)
		})
	}
}

// TestCollectFiltered_MoreWithFilter counts only the posts that pass the filter as another page
func TestCollectFiltered_MoreWithFilter(t *testing.T) {

	// 6 posts, newest first (6 down to 1). Only the even ones pass: 6, 4, 2
	onlyEven := func(object object.Status) bool { return object.MediaAttachments != nil }

	_, statuses, next, err := collectFiltered(3, collectFilteredFixture(6, 3), convertStreamsForTest, onlyEven)
	require.NoError(t, err)
	require.Len(t, statuses, 3)
	require.Equal(t, int64(0), next, "the only older posts left are filtered out")

	_, statuses, next, err = collectFiltered(2, collectFilteredFixture(6, 2), convertStreamsForTest, onlyEven)
	require.NoError(t, err)
	require.Len(t, statuses, 2)
	require.Equal(t, int64(4), next, "a third post that passes exists")
}

// seedHome puts count posts on a User's home feed and returns their ids, newest first
func (test followTestServer) seedHome(t *testing.T, userID primitive.ObjectID, count int) []string {

	t.Helper()

	ids := make([]string, 0, count)

	for index := 0; index < count; index++ {
		item := test.homeNewsItem(t, userID, "post")
		ids = append([]string{item.NewsItemID.Hex()}, ids...)
	}

	return ids
}

// TestHomeTimeline_NextLinkBoundaries checks both home routes against the page sizes where "is there more?" is easy to get wrong
func TestHomeTimeline_NextLinkBoundaries(t *testing.T) {

	for _, test := range []struct {
		name  string
		posts int
		limit string
		size  int
		next  bool
	}{
		{"no posts", 0, "3", 0, false},
		{"one short page", 2, "3", 2, false},
		{"exactly one full page", 3, "3", 3, false},
		{"one more than a page", 4, "3", 3, true},
		{"two full pages", 6, "3", 3, true},
	} {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			bob := server.newUser(t, "bob")
			ids := server.seedHome(t, alice.UserID, test.posts)

			// Someone else's posts never count toward Alice's next page
			server.seedHome(t, bob.UserID, 5)

			token := server.tokenFor(t, alice, "read")

			// Emissary's route
			recorder := server.emissaryHome(token, "limit="+test.limit)
			entries := homeEntries(t, recorder)
			require.Len(t, entries, test.size)

			link := recorder.Header().Get("Link")
			require.Equal(t, test.next, containsRel(link, "next"), link)
			require.Equal(t, test.size > 0, containsRel(link, "prev"), "prev is unchanged: sent whenever the page has items")

			// Mastodon's route reads the same page
			statuses, pageInfo, err := GetTimeline_Home(server.server)(alice, txn.GetTimeline_Home{Host: server.hostname, Limit: 3})
			require.NoError(t, err)
			require.Len(t, statuses, test.size)
			require.Equal(t, test.next, pageInfo.MaxID != "")
			require.Equal(t, test.size > 0, pageInfo.MinID != "")

			for index, status := range statuses {
				require.Equal(t, ids[index], status.ID)
			}

			// When there is a next page, following it gives the older posts and then ends
			if test.next {
				older, olderInfo, err := GetTimeline_Home(server.server)(alice, txn.GetTimeline_Home{Host: server.hostname, Limit: 3, MaxID: pageInfo.MaxID})
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
				require.Equal(t, test.posts > 6, olderInfo.MaxID != "")
			}
		})
	}
}

// TestHomeTimeline_PrevStillWorks checks min_id paging still returns newer posts and a prev cursor
func TestHomeTimeline_PrevStillWorks(t *testing.T) {

	server := newFollowTestServer(t)
	alice := server.newUser(t, "alice")
	ids := server.seedHome(t, alice.UserID, 5)

	first, info, err := GetTimeline_Home(server.server)(alice, txn.GetTimeline_Home{Host: server.hostname, Limit: 2})
	require.NoError(t, err)
	require.Len(t, first, 2)
	require.Equal(t, ids[0], first[0].ID)
	require.NotEmpty(t, info.MinID)

	// A new post arrives, and the client asks for what is newer than its newest
	newest := server.homeNewsItem(t, alice.UserID, "fresh")

	newer, newerInfo, err := GetTimeline_Home(server.server)(alice, txn.GetTimeline_Home{Host: server.hostname, Limit: 2, MinID: info.MinID})
	require.NoError(t, err)
	require.Len(t, newer, 1)
	require.Equal(t, newest.NewsItemID.Hex(), newer[0].ID)
	require.NotEmpty(t, newerInfo.MinID)

	// Nothing newer than that: an empty page, no links
	none, noneInfo, err := GetTimeline_Home(server.server)(alice, txn.GetTimeline_Home{Host: server.hostname, Limit: 2, MinID: newerInfo.MinID})
	require.NoError(t, err)
	require.Empty(t, none)
	require.Equal(t, "", noneInfo.MaxID)
	require.Equal(t, "", noneInfo.MinID)
}

// pagedListCase is a page size where the "is there more?" answer is easy to get wrong
type pagedListCase struct {
	name  string
	items int
	limit int64
	size  int
	next  bool
}

var pagedListCases = []pagedListCase{
	{"empty", 0, 3, 0, false},
	{"one short page", 2, 3, 2, false},
	{"exactly one full page", 3, 3, 3, false},
	{"one more than a page", 4, 3, 3, true},
}

// TestFollowedTags_NextLinkBoundaries checks followed_tags, which pages by the time each tag was followed
func TestFollowedTags_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			bob := server.newUser(t, "bob")

			session, cancel, err := server.domain.Session(10 * time.Second)
			require.NoError(t, err)
			defer cancel()

			for _, owner := range []primitive.ObjectID{alice.UserID, bob.UserID} {
				for index := 0; index < test.items; index++ {
					follow := model.NewTagFollow()
					follow.UserID = owner
					follow.Name = "tag" + strconv.Itoa(index)
					follow.Value = follow.Name
					require.NoError(t, server.domain.TagFollow().Save(session, &follow, "test"))
					time.Sleep(3 * time.Millisecond)
				}
			}

			tags, info, err := GetFollowedTags(server.server)(alice, txn.GetFollowedTags{Host: server.hostname, Limit: test.limit})
			require.NoError(t, err)
			require.Len(t, tags, test.size)
			require.Equal(t, test.next, info.MaxID != "")
			require.Equal(t, test.size > 0, info.MinID != "")

			if test.next {
				older, _, err := GetFollowedTags(server.server)(alice, txn.GetFollowedTags{Host: server.hostname, Limit: test.limit, MaxID: info.MaxID})
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
			}
		})
	}
}

// TestBookmarks_NextLinkBoundaries checks bookmarks, which page by the time each post was saved
func TestBookmarks_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")

			session, cancel, err := server.domain.Session(10 * time.Second)
			require.NoError(t, err)
			defer cancel()

			for index := 0; index < test.items; index++ {
				bookmark := model.NewBookmark()
				bookmark.UserID = alice.UserID
				bookmark.URL = "https://unreachable.invalid/posts/" + strconv.Itoa(index)
				require.NoError(t, server.domain.Bookmark().Save(session, &bookmark, "test"))
				time.Sleep(3 * time.Millisecond)
			}

			_, info, err := GetBookmarks(server.server)(alice, txn.GetBookmarks{Host: server.hostname, Limit: test.limit})
			require.NoError(t, err)
			require.Equal(t, test.next, info.MaxID != "")
			require.Equal(t, test.size > 0, info.MinID != "")

			if test.next {
				_, olderInfo, err := GetBookmarks(server.server)(alice, txn.GetBookmarks{Host: server.hostname, Limit: test.limit, MaxID: info.MaxID})
				require.NoError(t, err)
				require.NotEqual(t, "", olderInfo.MinID, "a next link never leads to an empty page")
			}
		})
	}
}

// TestCollectFiltered_RoundCap covers a search that hits its round cap, the case where a filter
// rejects whole batches and no post is kept
func TestCollectFiltered_RoundCap(t *testing.T) {

	none := func(object.Status) bool { return false }

	// 30 posts at 3 per batch: the four rounds read 30..19 and keep nothing, with older posts left
	streams, statuses, next, err := collectFiltered(3, collectFilteredFixture(30, 3), convertStreamsForTest, none)
	require.NoError(t, err)
	require.Empty(t, streams)
	require.Empty(t, statuses)
	require.Equal(t, int64(19), next, "the client is told where to continue, even with nothing kept")
	require.Equal(t, "19", streamPageInfo(streams, next).MaxID)

	// Exactly as many posts as the four rounds read: the cap ends the search with nothing older behind it
	_, _, next, err = collectFiltered(3, collectFilteredFixture(12, 3), convertStreamsForTest, none)
	require.NoError(t, err)
	require.Equal(t, int64(0), next, "no next page is promised when the cap lands on the last post")

	// One post kept before the cap: the cursor is where the search stopped, so the filtered-out posts
	// between the kept post and the cap are not read a second time
	keptFirst := false
	keepFirst := func(object.Status) bool {
		result := !keptFirst
		keptFirst = true
		return result
	}

	streams, _, next, err = collectFiltered(3, collectFilteredFixture(30, 3), convertStreamsForTest, keepFirst)
	require.NoError(t, err)
	require.Len(t, streams, 1)
	require.Equal(t, int64(30), streams[0].CreateDate)
	require.Equal(t, int64(19), next)

	// A limit below one asks for nothing
	streams, statuses, next, err = collectFiltered(0, collectFilteredFixture(5, 3), convertStreamsForTest, none)
	require.NoError(t, err)
	require.Empty(t, streams)
	require.Empty(t, statuses)
	require.Equal(t, int64(0), next)
}

// A post that shares the extra post's time waits for the next page, which starts below the post before them
func TestCollectFiltered_TieAtThePageEdge(t *testing.T) {

	dates := []int64{9, 8, 7, 7, 6}

	fetch := func(before int64) ([]model.Stream, error) {

		batch := []model.Stream{}

		for _, date := range dates {
			if before == 0 || date < before {
				post := model.NewStream()
				post.CreateDate = date
				batch = append(batch, post)
			}
		}

		return batch, nil
	}

	all := func(object.Status) bool { return true }

	streams, statuses, next, err := collectFiltered(3, fetch, convertStreamsForTest, all)
	require.NoError(t, err)
	require.Len(t, streams, 2)
	require.Len(t, statuses, 2)
	require.Equal(t, int64(8), next, "the next page starts below 8, so both posts at 7 are on it")

	// Without a tie the page is full
	dates = []int64{9, 8, 7, 6, 6}
	streams, _, next, err = collectFiltered(3, fetch, convertStreamsForTest, all)
	require.NoError(t, err)
	require.Len(t, streams, 3)
	require.Equal(t, int64(7), next)

	// A page made only of one time stays whole
	dates = []int64{5, 5, 5, 5}
	streams, _, next, err = collectFiltered(3, fetch, convertStreamsForTest, all)
	require.NoError(t, err)
	require.Len(t, streams, 3)
	require.Equal(t, int64(5), next)
}
