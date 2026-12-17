package mastodon

import (
	"strconv"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/toot"
	"github.com/benpate/toot/txn"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests cover the paged routes that read one row past the page size to learn whether an older
// page exists: notifications, list timelines, a remote account's posts from the news feed, blocks,
// favourites and the accounts that reacted to a post.  Each runs the page sizes where the answer is
// easy to get wrong (see pagedListCases) and then follows the next link, which must never be empty.

// savedRow writes one row straight to a collection, then waits a moment so the next row has a later createDate
func (test followTestServer) savedRow(t *testing.T, collection string, row data.Object) {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	require.NoError(t, session.Collection(collection).Save(row, "test"))
	time.Sleep(3 * time.Millisecond)
}

// requirePage checks a page's size and cursors against a pagedListCase
func requirePage(t *testing.T, test pagedListCase, size int, info toot.PageInfo) {

	t.Helper()

	require.Equal(t, test.size, size)
	require.Equal(t, test.next, info.MaxID != "", "next link: %+v", info)
	require.Equal(t, test.size > 0, info.MinID != "", "prev link: %+v", info)
}

func TestGetNotifications_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			bob := server.newUser(t, "bob")

			// Someone else's notifications never count toward Alice's next page
			for _, owner := range []primitive.ObjectID{alice.UserID, bob.UserID} {
				for index := 0; index < test.items; index++ {
					notification := model.NewNotification()
					notification.UserID = owner
					notification.Type = model.NotificationTypeFollow
					notification.Actor.ProfileURL = "https://unreachable.invalid/users/" + strconv.Itoa(index)
					server.savedRow(t, "Notification", &notification)
				}
			}

			request := txn.GetNotifications{Host: server.hostname, Limit: test.limit}
			notifications, info, err := GetNotifications(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, len(notifications), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := GetNotifications(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
			}
		})
	}
}

func TestGetTimeline_List_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			folderID := primitive.NewObjectID()
			otherFolderID := primitive.NewObjectID()

			// Posts in another list never count toward this list's next page
			for _, folder := range []primitive.ObjectID{folderID, otherFolderID} {
				for index := 0; index < test.items; index++ {
					newsItem := server.homeNewsItem(t, alice.UserID, "post")
					newsItem.FolderID = folder
					session, cancel, err := server.domain.Session(10 * time.Second)
					require.NoError(t, err)
					require.NoError(t, server.domain.NewsFeed().Save(session, &newsItem, "test"))
					cancel()
				}
			}

			request := txn.GetTimeline_List{Host: server.hostname, ListID: folderID.Hex(), Limit: test.limit}
			statuses, info, err := GetTimeline_List(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, len(statuses), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := GetTimeline_List(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
			}
		})
	}
}

func TestAccountStatusesFromNewsFeed_NextLinkBoundaries(t *testing.T) {

	const accountURL = "https://unreachable.invalid/users/author"

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")

			session, cancel, err := server.domain.Session(30 * time.Second)
			require.NoError(t, err)
			defer cancel()

			// Posts by someone else do not count toward this account's next page
			for _, author := range []string{accountURL, "https://unreachable.invalid/users/other"} {
				for index := 0; index < test.items; index++ {
					newsItem := server.homeNewsItem(t, alice.UserID, "post")
					newsItem.Origin.URL = author
					newsItem.Origin.Type = model.OriginTypePrimary
					require.NoError(t, server.domain.NewsFeed().Save(session, &newsItem, "test"))
				}
			}

			request := txn.GetAccount_Statuses{Host: server.hostname, Limit: test.limit}
			statuses, info, err := accountStatusesFromNewsFeed(server.domain, session, alice, request, accountURL)
			require.NoError(t, err)
			requirePage(t, test, len(statuses), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := accountStatusesFromNewsFeed(server.domain, session, alice, request, accountURL)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
			}
		})
	}
}

func TestGetBlocks_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			bob := server.newUser(t, "bob")

			// Blocks are per User, and a mute is not a block
			for _, owner := range []primitive.ObjectID{alice.UserID, bob.UserID} {
				for _, action := range []string{model.RuleActionBlock, model.RuleActionMute} {
					for index := 0; index < test.items; index++ {
						rule := model.NewRule()
						rule.UserID = owner
						rule.Action = action
						rule.Trigger = "https://unreachable.invalid/users/" + action + strconv.Itoa(index)
						rule.MatchKey = model.ActorMatchKeys(rule.Trigger)[0]

						// Written directly: Rule.Save resolves the actor's address over the network
						server.savedRow(t, "Rule", &rule)
					}
				}
			}

			request := txn.GetBlocks{Host: server.hostname, Limit: test.limit}
			accounts, info, err := GetBlocks(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, len(accounts), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := GetBlocks(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
			}
		})
	}
}

// savedResponses writes count responses of one type by different actors, for each owner, and returns the post
// they respond to.  The owner only names the actors: each row gets a User of its own, because the unique
// index on (User, Object, type) allows one reaction per User, and the reactor list does not filter by User.
func (test followTestServer) savedResponses(t *testing.T, responseType string, count int, owners ...primitive.ObjectID) string {

	t.Helper()

	// A post on this server's own domain, so no other server is asked who reacted
	postURL := "https://" + test.hostname + "/posts/liked"

	for _, owner := range owners {
		for index := 0; index < count; index++ {
			response := model.NewResponse()
			response.UserID = primitive.NewObjectID()
			response.Actor = "https://unreachable.invalid/users/" + owner.Hex() + "-" + strconv.Itoa(index)
			response.Object = postURL
			response.Type = responseType
			test.savedRow(t, "Response", &response)
		}
	}

	return postURL
}

func TestGetStatus_FavouritedBy_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			postURL := server.savedResponses(t, vocab.ActivityTypeLike, test.items, alice.UserID)

			// Boosts of the same post are a different list
			server.savedResponses(t, vocab.ActivityTypeAnnounce, 5, alice.UserID)

			request := txn.GetStatus_FavouritedBy{Host: server.hostname, ID: postURL, Limit: test.limit}
			accounts, info, err := GetStatus_FavouritedBy(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, len(accounts), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := GetStatus_FavouritedBy(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
			}
		})
	}
}

func TestGetFavourites_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := server.newUser(t, "alice")
			bob := server.newUser(t, "bob")

			// Each User's likes are their own
			for _, owner := range []primitive.ObjectID{alice.UserID, bob.UserID} {
				for index := 0; index < test.items; index++ {
					response := model.NewResponse()
					response.UserID = owner
					response.Object = "https://unreachable.invalid/posts/" + strconv.Itoa(index)
					response.Type = vocab.ActivityTypeLike
					server.savedRow(t, "Response", &response)
				}
			}

			// None of the liked posts is in the news feed, so no statuses come back; the cursors still follow the likes
			request := txn.GetFavourites{Host: server.hostname, Limit: test.limit}
			_, info, err := GetFavourites(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, test.size, info)

			if test.next {
				request.MaxID = info.MaxID
				_, olderInfo, err := GetFavourites(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEqual(t, "", olderInfo.MinID, "a next link never leads to an empty page")
			}
		})
	}
}

// publicPost saves a top-level post in a User's outbox that anyone may read, which is what the public
// timeline and a local account's statuses list
func (test followTestServer) publicPost(t *testing.T, owner primitive.ObjectID, name string) {

	t.Helper()
	test.publicPostWith(t, owner, name, "")
}

// publicPostWith is publicPost with a body.  An empty body leaves the post's content as it was.
func (test followTestServer) publicPostWith(t *testing.T, owner primitive.ObjectID, name string, body string) {

	t.Helper()

	stream := model.NewStream()
	stream.Label = name

	if body != "" {
		stream.Content = model.NewHTMLContent(body)
		stream.SocialRole = "Note"
	}

	stream.TemplateID = "outbox-message"
	stream.ParentID = owner
	stream.AttributedTo = model.PersonLink{UserID: owner}
	stream.PublishDate = time.Now().Add(-time.Hour).Unix()
	stream.UnPublishDate = time.Now().Add(24 * time.Hour).Unix()
	test.savedRow(t, "Stream", &stream)
}

// The caller owns the whole domain, so every post is visible and the test is about paging, not permissions
func domainOwner(user model.Authorization) model.Authorization {
	user.DomainOwner = true
	return user
}

func TestGetTimeline_Public_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := domainOwner(server.newUser(t, "alice"))

			for index := 0; index < test.items; index++ {
				server.publicPost(t, alice.UserID, "post "+strconv.Itoa(index))
			}

			request := txn.GetTimeline_Public{Host: server.hostname, Limit: test.limit}
			statuses, info, err := GetTimeline_Public(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, len(statuses), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := GetTimeline_Public(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
				require.NotEqual(t, statuses[len(statuses)-1].ID, older[0].ID, "the next page starts after the last post")
			}
		})
	}
}

func TestGetAccount_Statuses_NextLinkBoundaries(t *testing.T) {

	for _, test := range pagedListCases {
		t.Run(test.name, func(t *testing.T) {

			server := newFollowTestServer(t)
			alice := domainOwner(server.newUser(t, "alice"))
			bob := server.newUser(t, "bob")

			// Posts by someone else do not count toward Alice's next page
			for _, owner := range []primitive.ObjectID{alice.UserID, bob.UserID} {
				for index := 0; index < test.items; index++ {
					server.publicPost(t, owner, "post "+strconv.Itoa(index))
				}
			}

			request := txn.GetAccount_Statuses{Host: server.hostname, ID: alice.UserID.Hex(), Limit: test.limit}
			statuses, info, err := GetAccount_Statuses(server.server)(alice, request)
			require.NoError(t, err)
			requirePage(t, test, len(statuses), info)

			if test.next {
				request.MaxID = info.MaxID
				older, _, err := GetAccount_Statuses(server.server)(alice, request)
				require.NoError(t, err)
				require.NotEmpty(t, older, "a next link never leads to an empty page")
				require.NotEqual(t, statuses[len(statuses)-1].ID, older[0].ID)
			}
		})
	}
}
