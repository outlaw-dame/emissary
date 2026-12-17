package handler

import (
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
	"github.com/labstack/echo/v4"
)

/******************************************
 * Media Proxy
 *
 * /.media-proxy/<token> serves a copy of a picture that lives on another server, so readers' browsers
 * (and a strict img-src) only ever talk to this one.  The token is signed by this domain, names the
 * address and what the picture is for, and expires, so the route is not an open proxy.  Everything
 * else is in tools/mediaproxy.
 *
 * Every refusal is the same bare 404, whatever the reason (a forged token, an expired one, a domain
 * with the proxy turned off, a picture that is gone), so probing learns nothing.
 ******************************************/

// mediaProxyMaxAge is how long browsers and shared caches may keep a picture
const mediaProxyMaxAge = 24 * time.Hour

// mediaProxyFailureMaxAge is how long a missing picture's 404 may be kept, so a broken avatar is not requested again at once
const mediaProxyFailureMaxAge = 5 * time.Minute

// mediaProxyRetryAfter is the seconds a client is asked to wait when the proxy is busy
const mediaProxyRetryAfter = 5

// GetMediaProxy serves one proxied picture.
func GetMediaProxy(serverFactory *server.Factory) echo.HandlerFunc {

	return func(ctx echo.Context) error {

		factory, err := serverFactory.ByContext(ctx)

		if err != nil || !factory.Domain().Cached().ProxyRemoteMedia() {
			return mediaProxyNotFound(ctx)
		}

		signer, err := factory.MediaProxySigner()

		if err != nil {
			return mediaProxyNotFound(ctx)
		}

		return serveMediaProxy(ctx, signer, serverFactory.MediaProxy(), serverFactory.AllowPrivateIPs())
	}
}

// serveMediaProxy checks a request's token and answers with the picture it names.
func serveMediaProxy(ctx echo.Context, signer *mediaproxy.Signer, proxy *mediaproxy.Proxy, allowPrivate bool) error {

	rawURL, purpose, err := signer.Verify(ctx.Param("token"), time.Now())

	if err != nil {
		return mediaProxyNotFound(ctx)
	}

	picture, err := proxy.Get(ctx.Request().Context(), rawURL, purpose, allowPrivate)

	if errors.Is(err, mediaproxy.ErrBusy) {
		setMediaProxyHeaders(ctx)
		ctx.Response().Header().Set("Retry-After", strconv.Itoa(mediaProxyRetryAfter))
		ctx.Response().Header().Set("Cache-Control", "no-store")
		return ctx.NoContent(http.StatusServiceUnavailable)
	}

	if err != nil {
		return mediaProxyNotFound(ctx)
	}

	setMediaProxyHeaders(ctx)
	header := ctx.Response().Header()
	header.Set("ETag", picture.ETag)
	header.Set("Cache-Control", "public, max-age="+strconv.Itoa(int(mediaProxyMaxAge.Seconds())))

	if etagMatches(ctx.Request().Header.Get("If-None-Match"), picture.ETag) {
		return ctx.NoContent(http.StatusNotModified)
	}

	// RULE: the type comes from the copy this server drew, never from the remote server
	return ctx.Blob(http.StatusOK, picture.ContentType, picture.Body)
}

// mediaProxyNotFound is the one answer for every refusal.  It may be kept briefly, so a broken picture is not asked for again at once.
func mediaProxyNotFound(ctx echo.Context) error {
	setMediaProxyHeaders(ctx)
	ctx.Response().Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(int(mediaProxyFailureMaxAge.Seconds())))
	return ctx.NoContent(http.StatusNotFound)
}

// setMediaProxyHeaders writes the headers every answer from the proxy carries.  The body is passive
// data that is only ever shown in an <img>, so it needs no script, no frames, and no sniffing.
func setMediaProxyHeaders(ctx echo.Context) {
	header := ctx.Response().Header()
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	header.Set("Cross-Origin-Resource-Policy", "cross-origin")
	header.Set("Referrer-Policy", "no-referrer")
}

// etagMatches returns TRUE if an If-None-Match header names the ETag (or is "*").
func etagMatches(header string, etag string) bool {

	for _, candidate := range strings.Split(header, ",") {

		candidate = strings.TrimPrefix(strings.TrimSpace(candidate), "W/")

		if candidate == "*" || candidate == etag {
			return true
		}
	}

	return false
}
