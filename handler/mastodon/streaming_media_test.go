package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/realtime"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
	"github.com/benpate/toot/object"
	"github.com/stretchr/testify/require"
)

const (
	streamAvatar = "https://pictures.example/avatar.png"
	streamHeader = "https://pictures.example/header.png"
	streamPhoto  = "https://pictures.example/photo.gif"
	streamClip   = "https://pictures.example/clip.mp4"
)

// streamingRemote serves one actor with an avatar and a header, and one post with a picture and a video.
// The picture addresses are never fetched: only the addresses in the events are looked at.
func streamingRemote(t *testing.T) (actorURL string, postURL string) {

	t.Helper()

	var base string

	remote := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {

		writer.Header().Set("Content-Type", "application/activity+json")

		var document map[string]any

		switch request.URL.Path {

		case "/users/author":
			document = map[string]any{
				"id":                base + "/users/author",
				"type":              "Person",
				"preferredUsername": "author",
				"name":              "Author",
				"inbox":             base + "/users/author/inbox",
				"outbox":            base + "/users/author/outbox",
				"icon":              map[string]any{"type": "Image", "mediaType": "image/png", "url": streamAvatar},
				"image":             map[string]any{"type": "Image", "mediaType": "image/png", "url": streamHeader},
			}

		case "/posts/one":
			document = map[string]any{
				"id":           base + "/posts/one",
				"type":         "Note",
				"attributedTo": base + "/users/author",
				"published":    "2026-09-18T09:00:00Z",
				"to":           []string{"https://www.w3.org/ns/activitystreams#Public"},
				"content":      "<p>hello</p>",
				"attachment": []map[string]any{
					{"type": "Image", "mediaType": "image/gif", "url": streamPhoto},
					{"type": "Video", "mediaType": "video/mp4", "url": streamClip},
				},
			}

		default:
			writer.WriteHeader(http.StatusNotFound)
			return
		}

		document["@context"] = "https://www.w3.org/ns/activitystreams"
		_ = json.NewEncoder(writer).Encode(document)
	}))

	t.Cleanup(remote.Close)
	base = remote.URL

	return base + "/users/author", base + "/posts/one"
}

func isProxied(address string) bool {
	return strings.Contains(address, mediaproxy.PathPrefix)
}

// A message for a post, and one for a notification, both from an actor on another server
func streamingMessages(t *testing.T, test followTestServer, user model.Authorization) (update realtime.Message, notification realtime.Message) {

	t.Helper()

	actorURL, postURL := streamingRemote(t)

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	newsItem := model.NewNewsItem()
	newsItem.UserID = user.UserID
	newsItem.URL = postURL
	newsItem.Origin.URL = actorURL
	newsItem.Origin.Type = model.OriginTypePrimary
	newsItem.PublishDate = time.Now().Unix()
	require.NoError(t, test.domain.NewsFeed().Save(session, &newsItem, "test"))

	follow := model.NewNotification()
	follow.UserID = user.UserID
	follow.Type = model.NotificationTypeFollow
	follow.Actor = model.PersonLink{Name: "Author", Username: "author@pictures.example", ProfileURL: actorURL, IconURL: streamAvatar}
	require.NoError(t, test.domain.Notification().Save(session, &follow, "test"))

	update = realtime.NewMessage_NewsItem(user.UserID)
	update.RecordID = newsItem.NewsItemID

	notification = realtime.NewMessage_Notification(user.UserID)
	notification.RecordID = follow.NotificationID

	return update, notification
}

func streamingSubs() *streamingSubscriptions {
	subs := newStreamingSubscriptions()
	subs.set(streamUser, true)
	return subs
}

func decodePayload(t *testing.T, event streamingEvent, into any) {
	t.Helper()
	require.NoError(t, json.Unmarshal([]byte(event.Payload), into))
}

// Pictures in a streamed update and notification go through the proxy, like the REST API's
func TestStreamingEvents_ServePicturesThroughTheProxy(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	update, notification := streamingMessages(t, test, alice)

	var made atomic.Int32
	media := func() MediaRewriter {
		made.Add(1)
		return MediaRewriterFor(test.server, test.domain)
	}

	signer, err := test.domain.MediaProxySigner()
	require.NoError(t, err)

	events := streamingEventsFor(test.domain, media, alice, update, streamingSubs())
	require.Len(t, events, 1)
	require.Equal(t, "update", events[0].Event)

	var status object.Status
	decodePayload(t, events[0], &status)

	require.True(t, isProxied(status.Account.Avatar), status.Account.Avatar)
	require.True(t, isProxied(status.Account.Header), status.Account.Header)
	require.NotContains(t, events[0].Payload, "pictures.example/avatar", "the remote address is inside the signed token")
	require.Len(t, status.MediaAttachments, 2)

	// The picture is proxied for the media purpose, the video is left alone
	photo := status.MediaAttachments[0]
	require.Equal(t, "image", photo.Type)
	require.True(t, isProxied(photo.URL), photo.URL)
	require.True(t, isProxied(photo.PreviewURL), photo.PreviewURL)

	address, purpose, err := signer.Verify(photo.URL[strings.Index(photo.URL, mediaproxy.PathPrefix)+len(mediaproxy.PathPrefix):], time.Now())
	require.NoError(t, err)
	require.Equal(t, streamPhoto, address)
	require.Equal(t, mediaproxy.Media, purpose)

	require.Equal(t, streamClip, status.MediaAttachments[1].URL, "a video is not proxied")

	// A notification carries the actor's avatar
	events = streamingEventsFor(test.domain, media, alice, notification, streamingSubs())
	require.Len(t, events, 1)
	require.Equal(t, "notification", events[0].Event)

	var sent object.Notification
	decodePayload(t, events[0], &sent)
	require.True(t, isProxied(sent.Account.Avatar), sent.Account.Avatar)

	// Each message got its own rewriter, so a long stream never signs with the time it opened at
	require.Equal(t, int32(2), made.Load())
}

// Without a rewriter the addresses are left as they are
func TestStreamingEvents_NoRewriterLeavesAddresses(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	update, notification := streamingMessages(t, test, alice)

	events := streamingEventsFor(test.domain, nil, alice, update, streamingSubs())
	require.Len(t, events, 1)

	var status object.Status
	decodePayload(t, events[0], &status)
	require.Equal(t, streamAvatar, status.Account.Avatar)
	require.Equal(t, streamPhoto, status.MediaAttachments[0].URL)

	events = streamingEventsFor(test.domain, func() MediaRewriter { return nil }, alice, notification, streamingSubs())
	require.Len(t, events, 1)

	var sent object.Notification
	decodePayload(t, events[0], &sent)
	require.Equal(t, streamAvatar, sent.Account.Avatar)
}

// A domain that turned the proxy off has no rewriter, so its streams carry the direct addresses too
func TestStreamingEvents_ProxyTurnedOffLeavesAddresses(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	update, _ := streamingMessages(t, test, alice)

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	writable := model.NewWritableDomain()
	require.NoError(t, test.domain.Domain().Load(session, &writable))
	writable.DirectRemoteMedia = true
	require.NoError(t, test.domain.Domain().Save(session, &writable, "test"))

	require.Nil(t, MediaRewriterFor(test.server, test.domain))

	events := streamingEventsFor(test.domain, func() MediaRewriter { return MediaRewriterFor(test.server, test.domain) }, alice, update, streamingSubs())
	require.Len(t, events, 1)

	var status object.Status
	decodePayload(t, events[0], &status)
	require.Equal(t, streamAvatar, status.Account.Avatar)
	require.Equal(t, streamPhoto, status.MediaAttachments[0].URL)
}

// A message for someone else's record still loads nothing, rewriter or not
func TestStreamingEvents_OtherUsersRecordIsNotSent(t *testing.T) {

	test := newFollowTestServer(t)
	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")
	update, _ := streamingMessages(t, test, alice)

	events := streamingEventsFor(test.domain, func() MediaRewriter { return MediaRewriterFor(test.server, test.domain) }, model.Authorization{UserID: bob.UserID}, update, streamingSubs())
	require.Empty(t, events)

}
