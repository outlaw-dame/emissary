package activitypub

import "net/http"

// credentialHeaders are the request headers that carry a signed-in User's credentials.  None of them takes part
// in verifying an ActivityPub request: HTTP Signatures travel in the Signature header.
var credentialHeaders = []string{"Authorization", "Cookie", "Proxy-Authorization"}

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
