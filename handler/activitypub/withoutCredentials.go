package activitypub

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/benpate/hannibal/router"
	"github.com/benpate/hannibal/streams"
)

// credentialHeaders are the request headers that carry a signed-in User's credentials.  None of them takes part
// in verifying an ActivityPub request: HTTP Signatures travel in the Signature header.
//
// NOTE: this is a denylist.  It covers every credential the outbox and inboxes read today.  A route that starts
// accepting a token in another header must add that header here, or the debug dump will print it.
var credentialHeaders = []string{"Authorization", "Cookie", "Set-Cookie", "Proxy-Authorization"}

// credentialQueryParameters are the query parameters that carry a token or secret.  The router's debug dump
// prints the request line, query included.
var credentialQueryParameters = []string{"access_token", "refresh_token", "id_token", "token", "api_key", "apikey", "password", "secret"}

// WithoutCredentials returns a copy of the request with its credential headers removed, for handing to hannibal's
// router.  At debug level the router prints every request it receives, headers and all, so a client-to-server
// POST to /@me/outbox would otherwise write the User's session cookie or bearer token into the server log.  The
// copy shares the original's body, and the original keeps its headers.
func WithoutCredentials(request *http.Request) *http.Request {

	result := request.Clone(request.Context())

	for _, name := range credentialHeaders {
		result.Header.Del(name)
	}

	return result
}

// WithoutQueryCredentials returns a copy of the request whose query string no longer carries a token or secret.
// It is for client-to-server routes only (the User's outbox).  Inbox requests are signed over their request
// target, so their query string must reach the signature check untouched.  A query that cannot be parsed is
// dropped whole, since it cannot be checked for secrets.  The request's body is not touched: on these routes
// it is the activity itself.
func WithoutQueryCredentials(request *http.Request) *http.Request {

	result := request.Clone(request.Context())

	if result.URL == nil || result.URL.RawQuery == "" {
		return result
	}

	values, err := url.ParseQuery(result.URL.RawQuery)

	if err != nil {
		result.URL.RawQuery = ""

		if result.RequestURI != "" {
			result.RequestURI = result.URL.RequestURI()
		}

		return result
	}

	for name := range values {
		for _, secret := range credentialQueryParameters {
			if strings.EqualFold(name, secret) {
				delete(values, name)
				break
			}
		}
	}

	result.URL.RawQuery = values.Encode()

	// The dump prints the request line from RequestURI when a server set it, so that must change too
	if result.RequestURI != "" {
		result.RequestURI = result.URL.RequestURI()
	}

	return result
}

// ReceiveClientRequest reads the activity a signed-in User posts to their outbox.  The User is already
// authenticated, and at debug level the router prints the request it receives, so the router is given a copy
// without the session cookie, bearer token or query-string token.
func ReceiveClientRequest(request *http.Request, client streams.Client, options ...router.Option) (streams.Document, error) {
	return router.ReceiveRequest(WithoutQueryCredentials(WithoutCredentials(request)), client, options...)
}
