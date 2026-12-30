// Package mediaproxy lets a server show pictures that live on other servers without sending its
// readers there.  A signed address names one remote picture and what it is for; the server fetches
// it once, decodes it, draws it again at a bounded size, and serves the copy.  See Signer for the
// addresses and Proxy for the fetching.
package mediaproxy

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Purpose says what a proxied picture is for.  It is part of what a signature covers, so an address
// made for an avatar cannot be replayed to fetch a larger preview.
type Purpose string

const (
	Avatar  Purpose = "avatar"  // A profile picture
	Header  Purpose = "header"  // A profile banner
	Preview Purpose = "preview" // A still of a picture attached to a post
	Media   Purpose = "media"   // A still or animated GIF picture attached to a post, at full size
)

// PathPrefix is where the proxy's addresses live on this server.
const PathPrefix = "/.media-proxy/"

const (
	tokenVersion   = "v1"
	maxURLLength   = 2048 // Longest remote address that will be signed
	maxTokenLength = 3200 // Longest token that will even be parsed: 2048 bytes of address as base64, plus the rest
	expiryBucket   = 24 * time.Hour
	keyContext     = "emissary media-proxy v1"
)

// ErrToken is returned for every token that is not valid.  It never says why, so a caller learns nothing from probing.
var ErrToken = errors.New("invalid media proxy token")

// Signer makes and checks the signed addresses.  The signing key is derived from a server secret
// and used for nothing else, so a signature made here cannot be used anywhere else.
type Signer struct {
	key []byte
}

// NewSigner returns a Signer for a server secret (at least 16 bytes, such as a domain's master key).
func NewSigner(secret []byte) (*Signer, error) {

	if len(secret) < 16 {
		return nil, errors.New("media proxy secret is too short")
	}

	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(keyContext))

	return &Signer{key: mac.Sum(nil)}, nil
}

// Token returns a signed token for a remote address and purpose, or "" when the address cannot be proxied.
//
// The expiry is rounded up to a day boundary, so the same address always gets the same token for
// a day.  That keeps API responses stable and lets browsers and CDNs cache the picture.  A token
// stays valid for between one and two days.  Each address has its own boundary (see bucketOffset),
// so tokens do not all roll over at the same moment.
//
// The route has no login, because a browser's image request carries no bearer token, so a token
// cannot be tied to a user.  A short life is what limits how long a leaked address keeps working.
func (signer *Signer) Token(rawURL string, purpose Purpose, now time.Time) string {

	if !Proxyable(rawURL) || !validPurpose(purpose) {
		return ""
	}

	bucket := int64(expiryBucket / time.Second)
	offset := bucketOffset(rawURL, bucket)
	expires := ((now.Unix()-offset)/bucket+2)*bucket + offset

	encodedURL := base64.RawURLEncoding.EncodeToString([]byte(rawURL))
	prefix := tokenVersion + "." + string(purpose) + "." + strconv.FormatInt(expires, 36) + "." + encodedURL

	return prefix + "." + base64.RawURLEncoding.EncodeToString(signer.sign(prefix))
}

// Address returns the full address of the proxied copy of a remote picture, or "" when it cannot be proxied.
// host is this server's address, such as "https://example.com".
func (signer *Signer) Address(host string, rawURL string, purpose Purpose, now time.Time) string {

	token := signer.Token(rawURL, purpose, now)

	if token == "" {
		return ""
	}

	return strings.TrimRight(host, "/") + PathPrefix + token
}

// Verify checks a token's signature and expiry, and returns the remote address and purpose it names.
func (signer *Signer) Verify(token string, now time.Time) (string, Purpose, error) {

	if len(token) > maxTokenLength {
		return "", "", ErrToken
	}

	parts := strings.Split(token, ".")

	if len(parts) != 5 || parts[0] != tokenVersion {
		return "", "", ErrToken
	}

	prefix := strings.Join(parts[:4], ".")
	signature, err := base64.RawURLEncoding.DecodeString(parts[4])

	if err != nil || !hmac.Equal(signature, signer.sign(prefix)) {
		return "", "", ErrToken
	}

	// Only a token this server signed gets this far, so the rest is checked for freshness, not trust
	purpose := Purpose(parts[1])
	expires, err := strconv.ParseInt(parts[2], 36, 64)

	if err != nil || expires <= now.Unix() || !validPurpose(purpose) {
		return "", "", ErrToken
	}

	rawURL, err := base64.RawURLEncoding.DecodeString(parts[3])

	if err != nil || !Proxyable(string(rawURL)) {
		return "", "", ErrToken
	}

	return string(rawURL), purpose, nil
}

func (signer *Signer) sign(message string) []byte {
	mac := hmac.New(sha256.New, signer.key)
	mac.Write([]byte(message))
	return mac.Sum(nil)
}

// bucketOffset spreads the day boundaries across the day, one fixed offset per address, so a page
// full of pictures does not need new addresses all at once.
func bucketOffset(rawURL string, bucket int64) int64 {
	sum := sha256.Sum256([]byte(rawURL))
	return int64(binary.BigEndian.Uint64(sum[:8]) % uint64(bucket)) // #nosec G115 -- the remainder is below bucket
}

func validPurpose(purpose Purpose) bool {

	switch purpose {
	case Avatar, Header, Preview, Media:
		return true
	}

	return false
}

// Proxyable returns TRUE for an address that may be signed: a plain http or https address with a host,
// no sign-in details, no fragment, and no characters that do not belong in an address.
func Proxyable(rawURL string) bool {

	if rawURL == "" || len(rawURL) > maxURLLength {
		return false
	}

	for _, character := range rawURL {
		if character <= ' ' || character == 0x7f {
			return false
		}
	}

	parsed, err := url.Parse(rawURL)

	if err != nil {
		return false
	}

	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return false
	}

	return parsed.Hostname() != "" && parsed.User == nil && parsed.Fragment == "" && parsed.Opaque == ""
}
