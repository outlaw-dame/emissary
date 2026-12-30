package handler

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/internal/testserver"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func mediaProxyRequest(t *testing.T, signer *mediaproxy.Signer, proxy *mediaproxy.Proxy, token string, headers map[string]string) *httptest.ResponseRecorder {

	t.Helper()

	e := echo.New()
	request := httptest.NewRequest(http.MethodGet, "/.media-proxy/"+token, nil)

	for name, value := range headers {
		request.Header.Set(name, value)
	}

	recorder := httptest.NewRecorder()
	ctx := e.NewContext(request, recorder)
	ctx.SetParamNames("token")
	ctx.SetParamValues(token)

	require.NoError(t, serveMediaProxy(ctx, signer, proxy, true))
	return recorder
}

func TestServeMediaProxy(t *testing.T) {

	canvas := image.NewNRGBA(image.Rect(0, 0, 900, 900))
	for x := range 900 {
		for y := range 900 {
			canvas.SetNRGBA(x, y, color.NRGBA{R: 10, G: uint8(x), B: uint8(y), A: 255})
		}
	}

	var original bytes.Buffer
	require.NoError(t, png.Encode(&original, canvas))

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/avatar":
			w.Header().Set("Content-Type", "text/html")
			w.Header().Set("Set-Cookie", "track=1")
			_, _ = w.Write(append(original.Bytes(), []byte("<script>alert(1)</script>")...))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(upstream.Close)

	signer, err := mediaproxy.NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)

	proxy := mediaproxy.New()
	token := signer.Token(upstream.URL+"/avatar", mediaproxy.Avatar, time.Now())

	t.Run("serves a redrawn copy with safe headers", func(t *testing.T) {

		recorder := mediaProxyRequest(t, signer, proxy, token, nil)

		require.Equal(t, http.StatusOK, recorder.Code)
		require.Equal(t, "image/jpeg", recorder.Header().Get("Content-Type"), "the remote server's text/html is ignored")
		require.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
		require.Equal(t, "default-src 'none'; sandbox", recorder.Header().Get("Content-Security-Policy"))
		require.Contains(t, recorder.Header().Get("Cache-Control"), "max-age=86400")
		require.NotEmpty(t, recorder.Header().Get("ETag"))
		require.Empty(t, recorder.Header().Get("Set-Cookie"), "nothing from the remote server is passed on")
		require.NotContains(t, recorder.Body.String(), "<script")

		config, format, err := image.DecodeConfig(bytes.NewReader(recorder.Body.Bytes()))
		require.NoError(t, err)
		require.Equal(t, "jpeg", format)
		require.Equal(t, 512, config.Width)
	})

	t.Run("answers a repeat request with 304", func(t *testing.T) {

		first := mediaProxyRequest(t, signer, proxy, token, nil)
		second := mediaProxyRequest(t, signer, proxy, token, map[string]string{"If-None-Match": first.Header().Get("ETag")})

		require.Equal(t, http.StatusNotModified, second.Code)
		require.Empty(t, second.Body.Bytes())
	})

	t.Run("refuses every bad token the same way", func(t *testing.T) {

		other, err := mediaproxy.NewSigner([]byte("ffffffffffffffffffffffffffffffff"))
		require.NoError(t, err)

		unsigned := signer.Token(upstream.URL+"/missing", mediaproxy.Avatar, time.Now())

		for name, bad := range map[string]string{
			"forged":  other.Token(upstream.URL+"/avatar", mediaproxy.Avatar, time.Now()),
			"expired": signer.Token(upstream.URL+"/avatar", mediaproxy.Avatar, time.Now().Add(-30*24*time.Hour)),
			"garbage": "not-a-token",
			"empty":   "",
			"edited":  strings.Replace(token, ".avatar.", ".header.", 1),
			"missing": unsigned, // signed, but the picture is gone
		} {
			recorder := mediaProxyRequest(t, signer, proxy, bad, nil)
			require.Equal(t, http.StatusNotFound, recorder.Code, name)
			require.Empty(t, recorder.Body.Bytes(), name)
			require.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"), name)
		}
	})
}

// When the proxy cannot finish in the reader's time, the answer is a 503 that says when to come back, never a 404 that would be cached as "gone".
func TestServeMediaProxy_AnswersBusyWith503(t *testing.T) {

	release := make(chan struct{})

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))

	t.Cleanup(upstream.Close)
	t.Cleanup(func() { close(release) })

	signer, err := mediaproxy.NewSigner([]byte("0123456789abcdef0123456789abcdef"))
	require.NoError(t, err)

	token := signer.Token(upstream.URL+"/slow", mediaproxy.Avatar, time.Now())

	// The reader gives up quickly, while the download is still waiting on the remote server
	requestContext, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()

	request := httptest.NewRequest(http.MethodGet, "/.media-proxy/"+token, nil).WithContext(requestContext)
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(request, recorder)
	ctx.SetParamNames("token")
	ctx.SetParamValues(token)

	require.NoError(t, serveMediaProxy(ctx, signer, mediaproxy.New(), true))

	require.Equal(t, http.StatusServiceUnavailable, recorder.Code)
	require.Equal(t, "5", recorder.Header().Get("Retry-After"))
	require.Equal(t, "no-store", recorder.Header().Get("Cache-Control"))
	require.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
	require.Empty(t, recorder.Body.Bytes())
}

func TestEtagMatches(t *testing.T) {

	require.True(t, etagMatches(`"abc"`, `"abc"`))
	require.True(t, etagMatches(`"x", "abc"`, `"abc"`))
	require.True(t, etagMatches(`W/"abc"`, `"abc"`))
	require.True(t, etagMatches(`*`, `"abc"`))
	require.False(t, etagMatches(`"abd"`, `"abc"`))
	require.False(t, etagMatches(``, `"abc"`))
}

// getMediaProxy sends a request for a token through GetMediaProxy itself, the way server.go routes it, so the
// domain is found from the request's Host as it is in production.
func getMediaProxy(t *testing.T, test testserver.Server, host string, token string) *httptest.ResponseRecorder {

	t.Helper()

	e := echo.New()
	e.GET("/.media-proxy/:token", GetMediaProxy(test.Server))

	request := httptest.NewRequest(http.MethodGet, "/.media-proxy/"+token, nil)
	request.Host = host
	recorder := httptest.NewRecorder()
	e.ServeHTTP(recorder, request)

	return recorder
}

func TestGetMediaProxy(t *testing.T) {

	var original bytes.Buffer
	require.NoError(t, png.Encode(&original, image.NewNRGBA(image.Rect(0, 0, 64, 64))))

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(original.Bytes())
	}))
	t.Cleanup(upstream.Close)

	test := testserver.New(t, "mediaproxy", nil)

	// The upstream is on a loopback address and a random port, which the proxy refuses unless private
	// addresses are allowed, as they are for development between machines
	settings := test.Server.Config()
	settings.AllowPrivateIPs = true
	require.NoError(t, test.Server.UpdateConfig(settings))
	require.True(t, test.Server.AllowPrivateIPs())

	signer, err := test.Domain.MediaProxySigner()
	require.NoError(t, err)

	token := signer.Token(upstream.URL+"/picture.png", mediaproxy.Avatar, time.Now())
	require.NotEmpty(t, token)

	assertRefused := func(t *testing.T, recorder *httptest.ResponseRecorder) {
		t.Helper()
		require.Equal(t, http.StatusNotFound, recorder.Code)
		require.Empty(t, recorder.Body.Bytes())
		require.Equal(t, "public, max-age=300", recorder.Header().Get("Cache-Control"))
		require.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
	}

	setDirect := func(direct bool) {
		session, cancel, err := test.Domain.Session(10 * time.Second)
		require.NoError(t, err)
		defer cancel()

		writable := model.NewWritableDomain()
		require.NoError(t, test.Domain.Domain().Load(session, &writable))
		writable.DirectRemoteMedia = direct
		require.NoError(t, test.Domain.Domain().Save(session, &writable, "test"))
	}

	t.Run("serves a picture for a token this domain signed", func(t *testing.T) {
		recorder := getMediaProxy(t, test, test.Hostname, token)
		require.Equal(t, http.StatusOK, recorder.Code)
		require.Contains(t, recorder.Header().Get("Content-Type"), "image/")
		require.Equal(t, "nosniff", recorder.Header().Get("X-Content-Type-Options"))
	})

	t.Run("a request for a domain this server does not host is a bare 404", func(t *testing.T) {
		assertRefused(t, getMediaProxy(t, test, "nobody-hosts-this.example", token))
	})

	t.Run("a token signed with another domain's key is refused", func(t *testing.T) {
		other, err := mediaproxy.NewSigner([]byte("ffffffffffffffffffffffffffffffff"))
		require.NoError(t, err)
		assertRefused(t, getMediaProxy(t, test, test.Hostname, other.Token(upstream.URL+"/picture.png", mediaproxy.Avatar, time.Now())))
	})

	t.Run("a domain with the proxy turned off refuses even a token that verifies", func(t *testing.T) {

		setDirect(true)
		t.Cleanup(func() { setDirect(false) })

		// The token is still good against the signer from before the setting changed
		_, _, err := signer.Verify(token, time.Now())
		require.NoError(t, err)

		assertRefused(t, getMediaProxy(t, test, test.Hostname, token))

		setDirect(false)
		require.Equal(t, http.StatusOK, getMediaProxy(t, test, test.Hostname, token).Code, "turning it back on restores it")
	})
}
