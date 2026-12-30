package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/internal/testserver"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
	"github.com/stretchr/testify/require"
)

func TestMediaRewriterFor(t *testing.T) {

	test := testserver.New(t, "rewriterfor", nil)
	host := test.Domain.Host()

	requestTo := func(hostname string) *http.Request {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/timelines/home", nil)
		request.Host = hostname
		return request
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

	t.Run("a remote picture is served from this domain", func(t *testing.T) {

		rewrite := mediaRewriterFor(test.Server, requestTo(test.Hostname))
		require.NotNil(t, rewrite)

		remote := "https://pictures.example/avatar.png"
		proxied := rewrite(remote, mediaproxy.Avatar)
		require.True(t, strings.HasPrefix(proxied, host+mediaproxy.PathPrefix), proxied)

		signer, err := test.Domain.MediaProxySigner()
		require.NoError(t, err)

		found, purpose, err := signer.Verify(strings.TrimPrefix(proxied, host+mediaproxy.PathPrefix), time.Now())
		require.NoError(t, err)
		require.Equal(t, remote, found)
		require.Equal(t, mediaproxy.Avatar, purpose)
	})

	t.Run("this domain's own pictures are left alone", func(t *testing.T) {

		rewrite := mediaRewriterFor(test.Server, requestTo(test.Hostname))
		require.NotNil(t, rewrite)

		for _, own := range []string{
			host + "/.attachments/a.webp",
			"https://" + test.Hostname + "/@alice/avatar.png",
			"https://alice." + test.Hostname + "/avatar.png", // a personalized subdomain
		} {
			require.Equal(t, own, rewrite(own, mediaproxy.Avatar), own)
		}
	})

	t.Run("a request for a domain this server does not host gets no rewriter", func(t *testing.T) {
		require.Nil(t, mediaRewriterFor(test.Server, requestTo("nobody-hosts-this.example")))
	})

	t.Run("a domain with the proxy turned off gets no rewriter, until it is turned back on", func(t *testing.T) {

		setDirect(true)
		t.Cleanup(func() { setDirect(false) })

		require.Nil(t, mediaRewriterFor(test.Server, requestTo(test.Hostname)))

		setDirect(false)

		rewrite := mediaRewriterFor(test.Server, requestTo(test.Hostname))
		require.NotNil(t, rewrite)
		require.True(t, strings.HasPrefix(rewrite("https://pictures.example/a.png", mediaproxy.Avatar), host+mediaproxy.PathPrefix))
	})
}
