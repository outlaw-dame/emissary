package mediaproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sync"
	"sync/atomic"
	"time"

	"github.com/benpate/derp"
	"github.com/benpate/remote"
	"github.com/rs/zerolog/log"
	"golang.org/x/sync/singleflight"
)

const (
	userAgent = "Emissary"

	fetchTimeout    = 10 * time.Second // Time for one download, from the first byte requested to the last received
	maxConcurrent   = 16               // Downloads in flight at once, across every host
	maxDecoding     = 4                // Pictures decoded and drawn at once
	hostInFlight    = 4                // Downloads in flight at once from one host
	hostPerWindow   = 240              // New downloads per window from one host
	hostWindow      = time.Minute
	maxHosts        = 4096
	cacheBytes      = 64 << 20
	cacheEntries    = 4096
	positiveTTL     = 6 * time.Hour
	negativeTTL     = 10 * time.Minute
	maxFailureBytes = 256 // Failures are cached by size too, so they cost a little
)

// ErrBusy means the proxy is working at its limit, or a host is.  The same request may work in a moment.
var ErrBusy = errors.New("media proxy is busy")

// ErrUnavailable means the picture could not be had: the remote server refused it, was unreachable, or sent something that is not a picture.
var ErrUnavailable = errors.New("remote picture is unavailable")

// Picture is a finished copy of a remote picture, ready to serve.
type Picture struct {
	Body        []byte
	ContentType string
	ETag        string // A strong validator over the bytes, quoted
}

// Stats counts what a Proxy has done since it started.  Only counts, never addresses.
type Stats struct {
	Hits, Misses, Fetches, Failures, Busy uint64
}

// Proxy fetches remote pictures, draws them again, and remembers the result.
type Proxy struct {
	fetch    func(ctx context.Context, rawURL string, maxBytes int64, allowPrivate bool) ([]byte, error)
	now      func() time.Time
	cache    *cache
	group    singleflight.Group
	hosts    *hostLimiter
	slots    chan struct{}
	decoding chan struct{}

	hits, misses, fetches, failures, busy atomic.Uint64
}

// New returns a Proxy that fetches over the network.
func New() *Proxy {
	return &Proxy{
		fetch:    fetchRemote,
		now:      time.Now,
		cache:    newCache(cacheBytes, cacheEntries),
		hosts:    newHostLimiter(hostInFlight, hostPerWindow, hostWindow, maxHosts),
		slots:    make(chan struct{}, maxConcurrent),
		decoding: make(chan struct{}, maxDecoding),
	}
}

// Stats returns the counts so far.
func (proxy *Proxy) Stats() Stats {
	return Stats{
		Hits: proxy.hits.Load(), Misses: proxy.misses.Load(), Fetches: proxy.fetches.Load(),
		Failures: proxy.failures.Load(), Busy: proxy.busy.Load(),
	}
}

// Get returns the redrawn copy of a remote picture.  The address must already be checked with
// Signer.Verify: Get trusts that it was signed, and only enforces what a signature cannot (that
// the address is public, and how hard any host is hit).  allowPrivate lets it reach private
// addresses and any port, for development on a private network.
//
// The caller's context bounds only the caller's wait.  The work itself is shared by every caller
// that asks for the same picture at the same time, so it runs on its own clock.
func (proxy *Proxy) Get(ctx context.Context, rawURL string, purpose Purpose, allowPrivate bool) (*Picture, error) {

	key := string(purpose) + "|" + rawURL
	now := proxy.now()

	if found := proxy.cache.get(key, now); found != nil {
		proxy.hits.Add(1)
		return found.picture()
	}

	proxy.misses.Add(1)

	// RULE: one download per picture at a time, however many readers ask for it
	resultChannel := proxy.group.DoChan(key, func() (any, error) {
		return proxy.load(key, rawURL, purpose, allowPrivate)
	})

	select {

	case result := <-resultChannel:

		if result.Err != nil {
			return nil, result.Err
		}

		return result.Val.(*Picture), nil

	case <-ctx.Done():
		return nil, fmt.Errorf("%w: %w", ErrBusy, ctx.Err())
	}
}

// load downloads and redraws one picture, and remembers the outcome, good or bad.
func (proxy *Proxy) load(key string, rawURL string, purpose Purpose, allowPrivate bool) (*Picture, error) {

	parsed, err := url.Parse(rawURL)

	if err != nil || !Proxyable(rawURL) {
		return nil, ErrUnavailable
	}

	host := parsed.Hostname()

	// RULE: a signed address is only a promise that this server chose the picture.  The server's own
	// choice can still be a bad one (a remote profile names its own picture), so only the web's
	// usual ports are fetched, unless the operator allowed private networks for development.
	if !allowPrivate && !standardPort(parsed) {
		proxy.remember(key, ErrUnavailable)
		return nil, ErrUnavailable
	}

	started := proxy.now()

	if !proxy.hosts.acquire(host, started) {
		proxy.busy.Add(1)
		return nil, ErrBusy
	}

	defer proxy.hosts.release(host)

	select {
	case proxy.slots <- struct{}{}:
		defer func() { <-proxy.slots }()
	default:
		proxy.busy.Add(1)
		return nil, ErrBusy
	}

	ctx, cancel := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancel()

	proxy.fetches.Add(1)
	body, err := proxy.fetch(ctx, rawURL, limitsFor(purpose).maxBytes, allowPrivate)

	if err != nil {
		return proxy.fail(key, host, purpose, started, "fetch", err)
	}

	// Decoding is the expensive part, so it has its own, smaller limit and its own clock
	decodeContext, cancelDecode := context.WithTimeout(context.Background(), fetchTimeout)
	defer cancelDecode()

	select {
	case proxy.decoding <- struct{}{}:
		defer func() { <-proxy.decoding }()
	case <-decodeContext.Done():
		proxy.busy.Add(1)
		return nil, ErrBusy
	}

	redrawn, err := Normalize(decodeContext, body, purpose)

	if err != nil {
		return proxy.fail(key, host, purpose, started, "decode", err)
	}

	checksum := sha256.Sum256(redrawn.Body)
	etag := `"` + hex.EncodeToString(checksum[:16]) + `"`

	proxy.cache.put(&entry{key: key, result: redrawn, etag: etag, expires: proxy.now().Add(positiveTTL), size: len(redrawn.Body)})

	log.Debug().Str("host", host).Str("purpose", string(purpose)).Int("bytes", len(redrawn.Body)).Dur("took", proxy.now().Sub(started)).Msg("media proxy: fetched")

	return &Picture{Body: redrawn.Body, ContentType: redrawn.ContentType, ETag: etag}, nil
}

// fail remembers a failure for a while, so a broken picture is not fetched again for every reader.
func (proxy *Proxy) fail(key string, host string, purpose Purpose, started time.Time, stage string, cause error) (*Picture, error) {

	proxy.failures.Add(1)

	// RULE: the log names the host and the stage, never the address (it can carry a token) and never the cause's text.
	log.Debug().Str("host", host).Str("purpose", string(purpose)).Str("stage", stage).Int("status", derp.ErrorCode(cause)).Dur("took", proxy.now().Sub(started)).Msg("media proxy: failed")

	proxy.remember(key, ErrUnavailable)
	return nil, ErrUnavailable
}

// remember stores a failure in the cache.
func (proxy *Proxy) remember(key string, failure error) {
	proxy.cache.put(&entry{key: key, failure: failure, expires: proxy.now().Add(negativeTTL), size: maxFailureBytes})
}

// picture turns a cached entry into an answer.
func (item *entry) picture() (*Picture, error) {

	if item.failure != nil {
		return nil, item.failure
	}

	return &Picture{Body: item.result.Body, ContentType: item.result.ContentType, ETag: item.etag}, nil
}

// standardPort returns TRUE for an address on the port its scheme implies, or on 80 or 443.
func standardPort(address *url.URL) bool {

	switch address.Port() {
	case "", "80", "443":
		return true
	}

	return false
}

// fetchRemote downloads one picture through the SSRF-guarded client.  That client resolves the
// host itself, refuses private addresses (unless allowed), connects to the address it checked,
// checks again on every redirect, and follows at most five.  It sends no cookies and no Referer.
func fetchRemote(ctx context.Context, rawURL string, maxBytes int64, allowPrivate bool) ([]byte, error) {

	var body []byte

	transaction := remote.Get(rawURL).
		Accept("image/*").
		UserAgent(userAgent).
		AllowPrivateIPs(allowPrivate).
		MaxResponseSize(maxBytes).
		WithContext(ctx).
		WithRoundTripper(guardedTransport(allowPrivate)).
		Result(&body)

	if err := transaction.Send(); err != nil {
		return nil, err
	}

	return body, nil
}

// guardedTransport returns the wrapper that puts the port rule on the client's transport and
// takes the transport off any HTTP(S)_PROXY setting.
//
// RULE: a proxy from the environment would change what the address guard sees.  The dialer
// checks the address it connects to, and with a proxy that is the proxy's, not the picture's,
// so the proxy would decide what this server can reach.  Pictures are always fetched directly.
func guardedTransport(allowPrivate bool) func(next http.RoundTripper) http.RoundTripper {
	return func(next http.RoundTripper) http.RoundTripper {
		return portGuard{next: withoutProxy(next), allowPrivate: allowPrivate}
	}
}

// directTransports remembers the proxy-free copy of each base transport, so connections are still
// pooled.  There are only ever two keys in production: the guarded transport and the default one.
var directTransports sync.Map

// withoutProxy returns a transport that does what next does but never uses a proxy.  Anything
// that is not an *http.Transport is returned as it is, because there is nothing to change.
func withoutProxy(next http.RoundTripper) http.RoundTripper {

	base, ok := next.(*http.Transport)

	if !ok || base.Proxy == nil {
		return next
	}

	if found, ok := directTransports.Load(base); ok {
		return found.(*http.Transport)
	}

	direct := base.Clone()
	direct.Proxy = nil

	found, _ := directTransports.LoadOrStore(base, direct)
	return found.(*http.Transport)
}

// portGuard applies the standard-port rule to every request the client makes, redirects included.
// The check in load only sees the address that was signed, and a public host can redirect to
// another public host on a port of its choosing.
type portGuard struct {
	next         http.RoundTripper
	allowPrivate bool
}

func (guard portGuard) RoundTrip(request *http.Request) (*http.Response, error) {

	if !guard.allowPrivate && !standardPort(request.URL) {
		return nil, ErrUnavailable
	}

	return guard.next.RoundTrip(request)
}
