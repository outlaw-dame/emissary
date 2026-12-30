package mastodon

import (
	"net/url"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/mediaproxy"
)

// MediaRewriter swaps the address of a picture on another server for the address of this server's proxied copy of
// it (see tools/mediaproxy), so a reader's browser never contacts the other server.  It returns the address it was given
// when the picture is already this server's own, and "" when the picture cannot be proxied, so that the
// default image is used in its place (see cleaner.sanitizeAccount).  A nil MediaRewriter leaves every address alone.
type MediaRewriter func(rawURL string, purpose mediaproxy.Purpose) string

// NewMediaRewriter returns a MediaRewriter for one domain.  host is the domain's address (such as
// "https://example.com"), and isLocal says whether a hostname belongs to this server (the domain itself, another
// domain it hosts, or a personalized subdomain), because those pictures are not proxied.
func NewMediaRewriter(host string, signer *mediaproxy.Signer, isLocal func(hostname string) bool, now time.Time) MediaRewriter {

	if signer == nil || host == "" {
		return nil
	}

	return func(rawURL string, purpose mediaproxy.Purpose) string {

		if rawURL == "" {
			return rawURL
		}

		parsed, err := url.Parse(rawURL)

		// RULE: a relative address is this server's own (the default avatar, an attachment path)
		if err != nil || (parsed.Scheme == "" && parsed.Host == "") {
			return rawURL
		}

		if hostname := strings.ToLower(parsed.Hostname()); isLocal != nil && isLocal(hostname) {
			return rawURL
		}

		return signer.Address(host, rawURL, purpose, now)
	}
}

// MediaRewriterFor returns the rewriter that serves other servers' pictures through one domain, or nil when
// that domain has turned its media proxy off or cannot sign (no master key).  It reads the clock when it is
// called, so a caller that lives a long time (a stream) must call it again for each thing it sends.
func MediaRewriterFor(serverFactory *server.Factory, factory *service.Factory) MediaRewriter {

	// A domain with the proxy turned off has no signer, and so no rewriter
	signer, err := factory.MediaProxySigner()

	if err != nil {
		return nil
	}

	// Pictures on this server's own domains, personalized subdomains included, are not proxied
	return NewMediaRewriter(factory.Host(), signer, serverFactory.ServesHostname, time.Now())
}
