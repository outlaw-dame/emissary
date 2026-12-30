package mastodon

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
	"github.com/benpate/toot/object"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

var rewriteNow = time.Date(2027, 1, 10, 12, 0, 0, 0, time.UTC)

func testRewriter(t *testing.T) (MediaRewriter, *mediaproxy.Signer) {
	t.Helper()
	signer, err := mediaproxy.NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)
	isLocal := func(hostname string) bool {
		return hostname == "qwerty.social" || strings.HasSuffix(hostname, ".qwerty.social")
	}
	return NewMediaRewriter("https://qwerty.social", signer, isLocal, rewriteNow), signer
}

func TestNewMediaRewriter_ProxiesOtherServersOnly(t *testing.T) {

	rewrite, signer := testRewriter(t)

	remote := "https://mastodon.example/avatars/a.png"
	proxied := rewrite(remote, mediaproxy.Avatar)

	require.True(t, strings.HasPrefix(proxied, "https://qwerty.social/.media-proxy/"), proxied)
	require.NotContains(t, proxied, "mastodon.example/avatars", "the remote address is inside the signed token, not readable in the path")

	token := strings.TrimPrefix(proxied, "https://qwerty.social/.media-proxy/")
	address, purpose, err := signer.Verify(token, rewriteNow)
	require.NoError(t, err)
	require.Equal(t, remote, address)
	require.Equal(t, mediaproxy.Avatar, purpose)

	// This server's own pictures, a relative path, and an empty value are not touched
	for _, own := range []string{"https://qwerty.social/.attachments/a.webp", "https://artist.qwerty.social/a.png", "/.themes/global/resources/avatar.png", ""} {
		require.Equal(t, own, rewrite(own, mediaproxy.Avatar), own)
	}

	// An address that cannot be proxied is dropped, so the default picture is used in its place
	require.Empty(t, rewrite("ftp://remote.example/a.png", mediaproxy.Avatar))
	require.Empty(t, rewrite("https://remote.example/"+strings.Repeat("a", 3000), mediaproxy.Avatar))
}

func TestNewMediaRewriter_NilWithoutASigner(t *testing.T) {
	require.Nil(t, NewMediaRewriter("https://qwerty.social", nil, nil, rewriteNow))
}

func TestSanitizeAccount_ServesRemotePicturesThroughTheProxy(t *testing.T) {

	rewrite, _ := testRewriter(t)

	account := object.Account{
		ID:           "1",
		Avatar:       "https://mastodon.example/a.png",
		AvatarStatic: "https://mastodon.example/a.png",
		Header:       "https://mastodon.example/h.png",
		HeaderStatic: "https://mastodon.example/h.png",
		Moved:        &object.Account{ID: "2", Avatar: "https://other.example/m.png"},
	}

	result := sanitizeEntityWith(account, "https://qwerty.social", rewrite).(object.Account)

	for _, address := range []string{result.Avatar, result.AvatarStatic, result.Header, result.HeaderStatic, result.Moved.Avatar} {
		require.True(t, strings.HasPrefix(address, "https://qwerty.social/.media-proxy/"), address)
	}

	require.NotEqual(t, result.Avatar, result.Header, "an avatar and a header are different purposes")

	// Without a rewriter nothing changes (the setting is off)
	untouched := sanitizeEntityWith(account, "https://qwerty.social", nil).(object.Account)
	require.Equal(t, "https://mastodon.example/a.png", untouched.Avatar)
}

func TestSanitizeAccount_LocalAccountsAndDefaultsAreUnchanged(t *testing.T) {

	rewrite, _ := testRewriter(t)

	local := object.Account{ID: "1", Avatar: "https://qwerty.social/@me/avatar.webp", Header: "https://qwerty.social/@me/header.webp"}
	result := sanitizeEntityWith(local, "https://qwerty.social", rewrite).(object.Account)
	require.Equal(t, local.Avatar, result.Avatar)
	require.Equal(t, local.Header, result.Header)

	// No picture: the server's default is filled in, and is not itself proxied
	bare := sanitizeEntityWith(object.Account{ID: "2"}, "https://qwerty.social", rewrite).(object.Account)
	require.Equal(t, "https://qwerty.social"+model.MastodonDefaultAvatarPath, bare.Avatar)
	require.Equal(t, "https://qwerty.social"+model.MastodonDefaultHeaderPath, bare.Header)

	// A picture that cannot be proxied is dropped and the default takes its place, never the direct address
	odd := sanitizeEntityWith(object.Account{ID: "3", Avatar: "https://remote.example/" + strings.Repeat("a", 3000)}, "https://qwerty.social", rewrite).(object.Account)
	require.Equal(t, "https://qwerty.social"+model.MastodonDefaultAvatarPath, odd.Avatar)
}

func TestSanitizeStatus_ProxiesAuthorsAndPreviewsOnly(t *testing.T) {

	rewrite, _ := testRewriter(t)

	status := object.Status{
		ID:      "1",
		Account: object.Account{ID: "a", Avatar: "https://mastodon.example/a.png"},
		MediaAttachments: []object.MediaAttachment{
			{ID: "m", Type: "image", URL: "https://mastodon.example/full.gif", PreviewURL: "https://mastodon.example/small.png", RemoteURL: "https://mastodon.example/full.gif"},
		},
	}

	result := sanitizeEntityWith(status, "https://qwerty.social", rewrite).(object.Status)

	require.True(t, strings.HasPrefix(result.Account.Avatar, "https://qwerty.social/.media-proxy/"))
	require.True(t, strings.HasPrefix(result.MediaAttachments[0].PreviewURL, "https://qwerty.social/.media-proxy/"))
	require.True(t, strings.HasPrefix(result.MediaAttachments[0].URL, "https://qwerty.social/.media-proxy/"), "an image is served through the proxy")
}

func TestSanitizeMedia_ProxiesImagesOnly(t *testing.T) {

	rewrite, signer := testRewriter(t)
	remote := "https://mastodon.example/full.gif"

	clean := func(media object.MediaAttachment) object.MediaAttachment {
		return sanitizeEntityWith(media, "https://qwerty.social", rewrite).(object.MediaAttachment)
	}

	// An image: url and remote_url carry the media purpose, the preview stays a preview
	image := clean(object.MediaAttachment{ID: "m", Type: "image", URL: remote, RemoteURL: remote, PreviewURL: "https://mastodon.example/small.png"})

	for name, address := range map[string]string{"url": image.URL, "remote_url": image.RemoteURL} {
		require.True(t, strings.HasPrefix(address, "https://qwerty.social/.media-proxy/"), name)
		found, purpose, err := signer.Verify(strings.TrimPrefix(address, "https://qwerty.social/.media-proxy/"), rewriteNow)
		require.NoError(t, err, name)
		require.Equal(t, remote, found, name)
		require.Equal(t, mediaproxy.Media, purpose, name)
	}

	_, purpose, err := signer.Verify(strings.TrimPrefix(image.PreviewURL, "https://qwerty.social/.media-proxy/"), rewriteNow)
	require.NoError(t, err)
	require.Equal(t, mediaproxy.Preview, purpose)

	// Video, gifv and audio cannot be redrawn here, and relaying them from a route with no login would be an
	// open bandwidth relay, so their files stay direct.  An unknown type is treated the same way.
	for _, kind := range []string{"video", "gifv", "audio", "unknown", ""} {
		other := clean(object.MediaAttachment{ID: "m", Type: kind, URL: "https://mastodon.example/clip.mp4", RemoteURL: "https://mastodon.example/clip.mp4"})
		require.Equal(t, "https://mastodon.example/clip.mp4", other.URL, kind)
		require.Equal(t, "https://mastodon.example/clip.mp4", other.RemoteURL, kind)
	}

	// This server's own files stay as they are (convert.MastodonURL already blanks a relative path, before the rewriter sees it)
	for _, own := range []string{"https://qwerty.social/.attachments/a.webp", "https://artist.qwerty.social/a.png"} {
		local := clean(object.MediaAttachment{ID: "m", Type: "image", URL: own, RemoteURL: own})
		require.Equal(t, own, local.URL, own)
		require.Equal(t, own, local.RemoteURL, own)
	}

	// Without a rewriter nothing changes
	plain := sanitizeEntityWith(object.MediaAttachment{ID: "m", Type: "image", URL: remote, RemoteURL: remote}, "https://qwerty.social", nil).(object.MediaAttachment)
	require.Equal(t, remote, plain.URL)
	require.Equal(t, remote, plain.RemoteURL)

	// An address the signer cannot sign comes back blank, as it does for an avatar
	tooLong := "https://mastodon.example/" + strings.Repeat("a", 3000)
	odd := clean(object.MediaAttachment{ID: "m", Type: "image", URL: tooLong, RemoteURL: tooLong})
	require.Empty(t, odd.URL)
	require.Empty(t, odd.RemoteURL)
}

// A hostile address must never come out as a proxy address that would fetch it.
func TestSanitizeAccount_HostileAddressesAreDroppedBeforeSigning(t *testing.T) {

	rewrite, _ := testRewriter(t)

	for _, hostile := range []string{"javascript:alert(1)", "data:image/svg+xml;base64,PHN2Zz48L3N2Zz4=", "file:///etc/passwd", "https://user:pass@remote.example/a.png"} {
		result := sanitizeEntityWith(object.Account{ID: "1", Avatar: hostile}, "https://qwerty.social", rewrite).(object.Account)
		require.NotContains(t, result.Avatar, "media-proxy", hostile)
		require.NotContains(t, result.Avatar, "javascript", hostile)
	}
}

func TestJSONSerializer_RewritesRemotePicturesOnAPIRoutes(t *testing.T) {

	rewrite, _ := testRewriter(t)

	serializer := JSONSerializer{
		Host:  func(*http.Request) string { return "https://qwerty.social" },
		Media: func(*http.Request) MediaRewriter { return rewrite },
	}

	e := echo.New()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/accounts/1", nil)
	recorder := httptest.NewRecorder()
	ctx := e.NewContext(request, recorder)
	ctx.SetPath("/api/v1/accounts/:id")

	require.NoError(t, serializer.Serialize(ctx, object.Account{ID: "1", Avatar: "https://mastodon.example/a.png"}, ""))

	var decoded object.Account
	require.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &decoded))
	require.True(t, strings.HasPrefix(decoded.Avatar, "https://qwerty.social/.media-proxy/"), decoded.Avatar)

	// A route outside /api/ is not touched
	other := httptest.NewRecorder()
	otherCtx := e.NewContext(httptest.NewRequest(http.MethodGet, "/x", nil), other)
	otherCtx.SetPath("/x")
	require.NoError(t, serializer.Serialize(otherCtx, object.Account{ID: "1", Avatar: "https://mastodon.example/a.png"}, ""))
	require.Contains(t, other.Body.String(), "https://mastodon.example/a.png")
}

// A link preview's picture is fetched by the viewer's browser, so it goes through the proxy.  The embed
// address is a page, not a picture, and custom emoji stay direct on purpose (see sanitizeEmoji).
func TestSanitizeCard_ProxiesTheImageOnly(t *testing.T) {

	rewrite, signer := testRewriter(t)
	card := object.PreviewCard{
		URL: "https://news.example/story", Image: "https://news.example/cover.jpg", EmbedURL: "https://news.example/embed",
	}

	result := sanitizeEntityWith(card, "https://qwerty.social", rewrite).(object.PreviewCard)

	require.True(t, strings.HasPrefix(result.Image, "https://qwerty.social/.media-proxy/"))
	found, purpose, err := signer.Verify(strings.TrimPrefix(result.Image, "https://qwerty.social/.media-proxy/"), rewriteNow)
	require.NoError(t, err)
	require.Equal(t, card.Image, found)
	require.Equal(t, mediaproxy.Preview, purpose)

	require.Equal(t, card.EmbedURL, result.EmbedURL)
	require.Equal(t, card.URL, result.URL)

	plain := sanitizeEntityWith(card, "https://qwerty.social", nil).(object.PreviewCard)
	require.Equal(t, card.Image, plain.Image)
}

func TestSanitizeEmoji_StaysDirect(t *testing.T) {

	rewrite, _ := testRewriter(t)
	emoji := object.CustomEmoji{ShortCode: "blob", URL: "https://mastodon.example/blob.png", StaticURL: "https://mastodon.example/blob_static.png"}

	result := sanitizeEntityWith(emoji, "https://qwerty.social", rewrite).(object.CustomEmoji)

	require.Equal(t, emoji.URL, result.URL)
	require.Equal(t, emoji.StaticURL, result.StaticURL)
}
