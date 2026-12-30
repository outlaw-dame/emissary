package main

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// A GET has to be safe to repeat and safe to trigger from another website, a mail scanner, or a link
// preview.  CrossOriginProtection only guards the other methods, so a GET that changes something has
// nothing in front of it.  These tests keep the route table honest about that.
//
// A route's handler cannot be inspected from here (Echo only keeps a closure), so the guard works from
// the path.  Any GET path that reads like it does something has to appear in one of the two lists
// below, and a new one fails until somebody has looked at it and written down why it is fine.  The
// full audit, with every route's severity, is in handler/AGENTS.md ("GET never changes state").

// getWrites are GET routes that change something on purpose.  Each one has a reason it cannot be a POST.
var getWrites = map[string]string{
	"/.checkout":                        "Creates a Stripe Checkout Session, then redirects to it.  The product page's link goes straight here.  Costs Stripe API calls only, and Stripe expires the session.",
	"/.checkout/response":               "Stripe's redirect lands here, so it has to be a GET.  Signed by the merchant JWT and checked against Stripe, then either attaches the Privilege to the signed-in Identity or emails a rate-limited claim code.",
	"/.sso":                             "Single sign-on hand-off from another system: a signed JWT in the query becomes a session cookie.  Off unless the owner turns it on.",
	"/oauth/clients/:provider":          "Owner only.  Writes a fresh state and code challenge onto the Connection, then redirects to the provider.  Worst case a forged click makes the owner restart a connection.",
	"/oauth/clients/:provider/callback": "The provider redirects the owner's browser here, so it has to be a GET.  The state saved by the step above must match, and PKCE binds the code.",
	"/oauth/clients/import/callback":    "Same as the connection callback, for importing an account from another server.  Signed-in User only, and the state must match their Import record.",
}

// getReviewed are GET routes whose path reads like an action, and that were read and found to only
// show a page, read data, or redirect.
var getReviewed = map[string]string{
	"/.imported":                                             "Looks up a local URL for an imported remote URL and redirects to it.",
	"/.intents/:intent":                                      "Redirects to the visitor's home server (a deliberate off-site hop, see AGENTS.md).  Writes nothing.",
	"/.intents/discover":                                     "Reads and prints the intents the visitor's server supports.",
	"/.media-proxy/:token":                                   "Only fetches a picture at an address this server signed, and only writes to the proxy's cache.  A forged or expired token gets a bare 404.",
	"/.mailchimp/webhook/:userConnectionId":                  "Mailchimp's validation ping.  Answers 200 and does nothing.  The POST does the work.",
	"/.ostatus/tunnel":                                       "Redirect to the follow settings page.  Nothing is saved until that page's form is posted.",
	"/.stripe-connect/connect":                               "Confirm page only.  POST creates the account, one per user.",
	"/.validate/group/token":                                 "Reads whether a token is free.",
	"/.validate/signupCode":                                  "Reads whether a signup code is valid.",
	"/.validate/stream/token":                                "Reads whether a token is free.",
	"/.well-known/oauth-authorization-server":                "Static metadata.",
	"/@guest/delete/:privilegeId":                            "Confirm prompt only.  POST cancels the subscription.",
	"/@guest/signin":                                         "Sign-in form.",
	"/@guest/signin/:jwt":                                    "Confirm page only.  POST redeems the single-use code.",
	"/@me/intent/announce":                                   "Confirm page.  The form posts back to do the work.",
	"/@me/intent/continue":                                   "Redirect to the next step.",
	"/@me/intent/create":                                     "Confirm page.  The form posts back to do the work.",
	"/@me/intent/dislike":                                    "Confirm page.  The form posts back to do the work.",
	"/@me/intent/follow":                                     "Confirm page.  The form posts back to do the work.",
	"/@me/intent/like":                                       "Confirm page.  The form posts back to do the work.",
	"/@me/newsfeed":                                          "Renders the newsfeed.",
	"/@me/newsfeed/:action":                                  "Runs a newsfeed action's GET steps, which only render.",
	"/@:userId/export":                                       "404.",
	"/@:userId/export/:collection":                           "Reads the User's own data for a move.  Needs an OAuth token with the portability scope.",
	"/@:userId/export/:collection/:recordId":                 "Reads one record, same token.",
	"/@:userId/export/complete":                              "Static page that says the move finished.",
	"/@:userId/export/emissary-stream/:streamId/attachments": "Reads, same token.",
	"/@:userId/export/emissary-stream/:streamId/attachments/:attachmentId":          "Reads, same token.",
	"/@:userId/export/emissary-stream/:streamId/attachments/:attachmentId/original": "Reads, same token.",
	"/oauth/authorize":        "Consent page.  POST issues the code.",
	"/oauth/clients/redirect": "Registered but does nothing yet.",
	"/oauth/metadata":         "Static client metadata.",
	"/register":               "Sign-up form.",
	"/register/:action":       "Sign-up form steps.",
	"/register/complete":      "Confirm page only.  HEAD and GET never redeem the emailed token.  POST creates the account.",
	"/signin":                 "Sign-in form.",
	"/signin/reset":           "Reset form.",
	"/signin/reset-code":      "Form for the emailed code.  POST sets the password.",
	"/signout":                "Page with a sign-out button.  POST signs out.",
}

// pathsThatReadLikeActions matches GET paths that deserve a second look.
var pathsThatReadLikeActions = regexp.MustCompile(`(?i)delete|remove|create|add|new|confirm|unsub|sign|follow|like|accept|reject|send|connect|callback|sso|checkout|intent|oauth|import|archive|tunnel|redirect|forward|reset|register|token|mark|clear|export|/complete`)

// exemptFromGetWriteReview names the families of GET routes that the path test skips, and why
func exemptFromGetWriteReview(path string) bool {

	switch {

	case strings.Contains(path, "/pub"), strings.HasPrefix(path, "/@application"), strings.HasPrefix(path, "/@service"):
		return true // ActivityPub documents and collections: JSON read from the database

	case strings.HasPrefix(path, "/api/"):
		return true // Mastodon API: toot-echo registers its GET routes for read-only endpoints

	case strings.Contains(path, "/sse"):
		return true // live streams that only read and relay

	case strings.HasPrefix(path, "/.themes/"), strings.HasPrefix(path, "/.templates/"), strings.HasPrefix(path, "/.widgets/"):
		return true // static bundles and resources
	}

	return false
}

// A GET path that reads like an action must be in one of the two lists, so a new one is reviewed
func TestGetRoutes_EveryActionLookingRouteIsReviewed(t *testing.T) {

	unreviewed := []string{}

	for _, path := range getPaths(makeTestRoutes()) {

		if exemptFromGetWriteReview(path) || !pathsThatReadLikeActions.MatchString(path) {
			continue
		}

		_, writes := getWrites[path]
		_, reviewed := getReviewed[path]

		if !writes && !reviewed {
			unreviewed = append(unreviewed, path)
		}
	}

	require.Empty(t, unreviewed,
		"these GET routes read like actions.  Make each a POST behind a confirm page.  If it only reads, add it to getReviewed.  If it must write, add it to getWrites with the reason")
}

// Both lists have to keep naming real routes, and no route can sit in both
func TestGetRoutes_ReviewListsHaveNoStaleEntries(t *testing.T) {

	paths := map[string]bool{}

	for _, path := range getPaths(makeTestRoutes()) {
		paths[path] = true
	}

	for path, reason := range getWrites {
		require.True(t, paths[path], "getWrites lists GET %s, which is not a route any more", path)
		require.NotEmpty(t, reason)
		_, both := getReviewed[path]
		require.False(t, both, "GET %s is in both lists", path)
	}

	for path, reason := range getReviewed {
		require.True(t, paths[path], "getReviewed lists GET %s, which is not a route any more", path)
		require.NotEmpty(t, reason)
	}
}

// The routes that used to change state on a GET now show a page, and the POST beside them does the work
func TestGetRoutes_FixedRoutesAlsoTakeAPost(t *testing.T) {

	e := makeTestRoutes()
	methods := map[string]map[string]bool{}

	for _, route := range e.Routes() {
		if methods[route.Path] == nil {
			methods[route.Path] = map[string]bool{}
		}
		methods[route.Path][route.Method] = true
	}

	for _, path := range []string{
		"/.stripe-connect/connect",
		"/@guest/signin/:jwt",
		"/register/complete",
		"/oauth/authorize",
		"/@:userId/:action", // follower-confirm, follower-unsubscribe, and every other profile action
	} {
		require.True(t, methods[path][http.MethodGet], "GET %s", path)
		require.True(t, methods[path][http.MethodPost], "POST %s must carry the write that GET no longer does", path)
	}
}

// follower-confirm is a profile action, so its POST goes through the standard middleware.  Another
// website must not be able to confirm a subscription by sending the visitor's browser there.
func TestFollowerConfirm_CrossOriginPostIsRefused(t *testing.T) {

	e := newStripeConnectRoutes()
	target := "/@alice/follower-confirm?followerId=000000000000000000000000&secret=x"

	for name, headers := range map[string]map[string]string{
		"cross-site fetch metadata": {"Sec-Fetch-Site": "cross-site"},
		"foreign origin":            {"Origin": "https://evil.example"},
	} {
		request := httptest.NewRequest(http.MethodPost, target, nil)

		for header, value := range headers {
			request.Header.Set(header, value)
		}

		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, request)
		require.Equal(t, http.StatusForbidden, recorder.Code, name)
	}
}
