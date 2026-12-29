package handler

import (
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/config"
	"github.com/EmissarySocial/emissary/internal/testserver"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/steranko"
	"github.com/golang-jwt/jwt/v5"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// guestRoutes is a real domain with the guest sign-in routes that server.go registers, and a throwaway SMTP
// server standing in for the mail provider
type guestRoutes struct {
	echo *echo.Echo
	test testserver.Server
	mail *signupMail
	now  *fakeClock
}

// fakeClock is a clock the tests move by hand
type fakeClock struct {
	lock  sync.Mutex
	value time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{value: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
}

func (clock *fakeClock) Now() time.Time {
	clock.lock.Lock()
	defer clock.lock.Unlock()
	return clock.value
}

func (clock *fakeClock) Advance(duration time.Duration) {
	clock.lock.Lock()
	defer clock.lock.Unlock()
	clock.value = clock.value.Add(duration)
}

// newGuestRoutes boots the domain.  When mailWorks is false, the SMTP port refuses connections.
func newGuestRoutes(t *testing.T, mailWorks bool) guestRoutes {

	t.Helper()

	mail := newSignupMail(t)
	port := mail.port(t)

	if !mailWorks {
		require.NoError(t, mail.listener.Close())
	}

	test := testserver.New(t, "guesttest", func(domain *config.Domain) {
		domain.SMTPConnection = config.SMTPConnection{Hostname: "127.0.0.1", Port: port}
		domain.Owner = config.Owner{DisplayName: "Test Owner", EmailAddress: "owner@example.invalid"}
	})

	// Load the same definitions a running server loads from its theme folder
	templates := "../_embed/templates/"

	definition, err := os.ReadFile(templates + "email-guest-code/email.hjson")
	require.NoError(t, err)
	require.NoError(t, test.Domain.ServerEmail().Add(os.DirFS(templates+"email-guest-code"), definition))

	for _, name := range []string{"global", "default"} {
		folder := templates + "theme-" + name
		definition, err := os.ReadFile(folder + "/theme.hjson")
		require.NoError(t, err)
		require.NoError(t, test.Domain.Theme().Add(name, os.DirFS(folder), definition))
	}
	test.Domain.Theme().Publish()

	// Each test gets its own limits, on its own clock, so tests cannot use up each other's allowance
	clock := newFakeClock()
	previous := guestCodeLimiter
	guestCodeLimiter = newGuestCodeLimits(clock.Now)
	t.Cleanup(func() { guestCodeLimiter = previous })

	// These are the registrations in server.go
	e := echo.New()
	e.HTTPErrorHandler = func(err error, ctx echo.Context) {
		if ctx.Response().Committed {
			return
		}
		t.Logf("%s %s: %v", ctx.Request().Method, ctx.Request().URL.Path, derp.RootMessage(err))
		_ = ctx.NoContent(derp.ErrorCode(err))
	}
	e.GET("/@guest/signin", WithFactory(test.Server, GetIdentitySignin))
	e.HEAD("/@guest/signin", WithFactory(test.Server, GetIdentitySignin))
	e.POST("/@guest/signin", WithFactory(test.Server, PostIdentitySignin))
	e.GET("/@guest/signin/:jwt", WithFactory(test.Server, GetIdentitySigninWithJWT))
	e.HEAD("/@guest/signin/:jwt", WithFactory(test.Server, GetIdentitySigninWithJWT))
	e.POST("/@guest/signin/:jwt", WithFactory(test.Server, PostIdentitySigninWithJWT))

	return guestRoutes{echo: e, test: test, mail: mail, now: clock}
}

// do sends a request to the real routes from the given client address
func (routes guestRoutes) do(method string, target string, form url.Values, clientIP string) *httptest.ResponseRecorder {

	var request *http.Request

	if form != nil {
		request = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		request = httptest.NewRequest(method, target, nil)
	}

	request.Host = routes.test.Hostname

	if clientIP != "" {
		request.RemoteAddr = net.JoinHostPort(clientIP, "4000")
	}

	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)
	return recorder
}

// requestCode asks for a signin code, as the form on /@guest/signin does
func (routes guestRoutes) requestCode(identifier string, clientIP string) *httptest.ResponseRecorder {
	return routes.do(http.MethodPost, "/@guest/signin", url.Values{"identifier": {identifier}}, clientIP)
}

// sentCount returns how many emails have been delivered so far
func (mail *signupMail) sentCount() int {
	mail.lock.Lock()
	defer mail.lock.Unlock()
	return len(mail.messages)
}

// guestCodeFromMail waits for the next email and returns the signin code in its link
func (mail *signupMail) guestCodeFromMail(t *testing.T) string {

	t.Helper()

	var message string

	require.Eventually(t, func() bool {
		mail.lock.Lock()
		defer mail.lock.Unlock()
		if len(mail.messages) == 0 {
			return false
		}
		message = mail.messages[0]
		mail.messages = mail.messages[1:]
		return true
	}, 10*time.Second, 25*time.Millisecond, "the signin email never arrived")

	message = strings.ReplaceAll(message, "=\r\n", "")
	message = strings.ReplaceAll(message, "=3D", "=")

	found := regexp.MustCompile(`/@guest/signin/([A-Za-z0-9_.-]+)`).FindStringSubmatch(message)
	require.Len(t, found, 2, "the signin email carries no link")
	return found[1]
}

// requireNoMail checks that nothing arrives, after giving a send a moment to happen
func (mail *signupMail) requireNoMail(t *testing.T) {
	t.Helper()
	time.Sleep(300 * time.Millisecond)
	require.Zero(t, mail.sentCount(), "no email should have been sent")
}

// counts reports how many Identities and used-code records exist
func (routes guestRoutes) counts(t *testing.T) (identities int64, usedCodes int64) {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	identities, err = routes.test.Domain.Identity().Count(session, exp.All())
	require.NoError(t, err)

	usedCodes, err = session.Collection("GuestCodeUse").Count(exp.All())
	require.NoError(t, err)

	return identities, usedCodes
}

// mint signs a code with the domain's real key, for the cases an email never produces
func (routes guestRoutes) mint(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()
	token, err := routes.test.Domain.JWT().NewToken(claims)
	require.NoError(t, err)
	return token
}

// mintValid builds claims for an email code that is good for an hour
func mintValid(email string) jwt.MapClaims {
	return jwt.MapClaims{"exp": time.Now().Add(time.Hour).Unix(), "T": model.IdentifierTypeEmail, "A": email}
}

// Loading either sign-in page, however often, changes nothing: no cookie, no email, no Identity, and the
// code in the link is not used up
func TestGuestSignin_GetHasNoSideEffects(t *testing.T) {

	routes := newGuestRoutes(t, true)

	// The form page
	for _, method := range []string{http.MethodGet, http.MethodHead} {
		response := routes.do(method, "/@guest/signin", nil, "")
		require.Equal(t, http.StatusOK, response.Code, method)
		require.Empty(t, response.Header().Values("Set-Cookie"), method)
	}

	// The page behind an emailed link
	routes.requestCode("reader@example.test", "")
	token := routes.mail.guestCodeFromMail(t)

	for range 3 {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response := routes.do(method, "/@guest/signin/"+token, nil, "")
			require.Equal(t, http.StatusOK, response.Code, method)
			require.Empty(t, response.Header().Values("Set-Cookie"), method)
			require.Equal(t, "no-store", response.Header().Get("Cache-Control"))

			if method == http.MethodGet {
				require.Contains(t, response.Body.String(), "r***@example.test")
				require.NotContains(t, response.Body.String(), "reader@example.test", "the address must stay masked")
				require.Contains(t, response.Body.String(), `action="/@guest/signin/`+token+`"`)
			}
		}
	}

	identities, used := routes.counts(t)
	require.Zero(t, identities)
	require.Zero(t, used)
	routes.mail.requireNoMail(t)

	// And the code still works afterwards
	response := routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "")
	require.Equal(t, http.StatusSeeOther, response.Code)
}

// The first POST signs the guest in and sends them on, and the same code never works again
func TestGuestSignin_CodeWorksOnce(t *testing.T) {

	routes := newGuestRoutes(t, true)

	routes.requestCode("reader@example.test", "")
	token := routes.mail.guestCodeFromMail(t)

	first := routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "")
	require.Equal(t, http.StatusSeeOther, first.Code, first.Body.String())
	require.Equal(t, "/@guest", first.Header().Get("Location"))
	require.NotEmpty(t, first.Header().Values("Set-Cookie"), "signing in sets the cookie")

	second := routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "")
	require.Equal(t, http.StatusGone, second.Code)
	require.Empty(t, second.Header().Values("Set-Cookie"))
	require.Empty(t, second.Header().Get("Location"))

	identities, used := routes.counts(t)
	require.EqualValues(t, 1, identities)
	require.EqualValues(t, 1, used)
}

// Ten browsers pressing the button at once get exactly one sign-in between them
func TestGuestSignin_ConcurrentPostsUseTheCodeOnce(t *testing.T) {

	routes := newGuestRoutes(t, true)

	routes.requestCode("race@example.test", "")
	token := routes.mail.guestCodeFromMail(t)

	const attempts = 10
	codes := make([]int, attempts)
	cookies := make([]int, attempts)

	var group sync.WaitGroup
	start := make(chan struct{})

	for index := range attempts {
		group.Add(1)
		go func() {
			defer group.Done()
			<-start
			response := routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "")
			codes[index] = response.Code
			cookies[index] = len(response.Header().Values("Set-Cookie"))
		}()
	}

	close(start)
	group.Wait()

	succeeded, signedIn := 0, 0

	for index := range attempts {
		if codes[index] == http.StatusSeeOther {
			succeeded++
		} else {
			require.Equal(t, http.StatusGone, codes[index])
		}
		if cookies[index] > 0 {
			signedIn++
		}
	}

	require.Equal(t, 1, succeeded, "codes: %v", codes)
	require.Equal(t, 1, signedIn)

	identities, used := routes.counts(t)
	require.EqualValues(t, 1, identities)
	require.EqualValues(t, 1, used)
}

// Codes that are expired, forged, edited, or not guest codes at all are all refused with the same answer
func TestGuestSignin_BadCodesAreRefusedAlike(t *testing.T) {

	routes := newGuestRoutes(t, true)

	routes.requestCode("reader@example.test", "")
	good := routes.mail.guestCodeFromMail(t)

	expired := mintValid("late@example.test")
	expired["exp"] = time.Now().Add(-time.Minute).Unix()

	noExpiry := mintValid("forever@example.test")
	delete(noExpiry, "exp")

	wrongType := mintValid("odd@example.test")
	wrongType["T"] = "SOMETHING"

	noAddress := mintValid("")

	// A code signed with a key that is not the domain's
	foreign, err := jwt.NewWithClaims(jwt.SigningMethodHS512, mintValid("forged@example.test")).SignedString([]byte("not the domain key"))
	require.NoError(t, err)

	// A good code with the first character of its signature changed.  (The last character of a base64
	// signature carries unused bits, so changing it can leave the signature as it was.)
	dot := strings.LastIndex(good, ".") + 1
	replacement := "A"
	if good[dot] == 'A' {
		replacement = "B"
	}
	tampered := good[:dot] + replacement + good[dot+1:]

	cases := map[string]string{
		"expired":    routes.mint(t, expired),
		"no expiry":  routes.mint(t, noExpiry),
		"wrong type": routes.mint(t, wrongType),
		"no address": routes.mint(t, noAddress),
		"foreign":    foreign,
		"tampered":   tampered,
		"garbage":    "not.a.token",
	}

	var firstBody string

	for name, token := range cases {

		for _, method := range []string{http.MethodGet, http.MethodPost} {
			var form url.Values
			if method == http.MethodPost {
				form = url.Values{}
			}

			response := routes.do(method, "/@guest/signin/"+token, form, "")
			require.Equal(t, http.StatusGone, response.Code, "%s %s", name, method)
			require.Empty(t, response.Header().Values("Set-Cookie"), "%s %s", name, method)

			if firstBody == "" {
				firstBody = response.Body.String()
			}
			require.Equal(t, firstBody, response.Body.String(), "%s %s must look like every other refusal", name, method)
		}
	}

	identities, used := routes.counts(t)
	require.Zero(t, identities)
	require.Zero(t, used)

	// The untouched code still works
	response := routes.do(http.MethodPost, "/@guest/signin/"+good, url.Values{}, "")
	require.Equal(t, http.StatusSeeOther, response.Code)
}

// A code sent before codes carried an ID still works, once
func TestGuestSignin_CodeWithoutAnIDWorksOnce(t *testing.T) {

	routes := newGuestRoutes(t, true)
	token := routes.mint(t, mintValid("old@example.test"))

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "").Code)
	require.Equal(t, http.StatusGone, routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "").Code)

	// Another old code is a different code
	other := routes.mint(t, mintValid("old2@example.test"))
	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, "/@guest/signin/"+other, url.Values{}, "").Code)
}

// Every code that the app sends carries its own random ID
func TestGuestSignin_EachCodeHasItsOwnID(t *testing.T) {

	routes := newGuestRoutes(t, true)

	// Different addresses so the per-address limit is not what this tests
	ids := map[string]bool{}

	for _, email := range []string{"one@example.test", "two@example.test", "three@example.test"} {
		routes.requestCode(email, "")
		claims := jwt.MapClaims{}
		_, _, err := jwt.NewParser().ParseUnverified(routes.mail.guestCodeFromMail(t), &claims)
		require.NoError(t, err)

		id, _ := claims["jti"].(string)
		require.Len(t, id, 32, "a 128-bit ID in hex")
		require.False(t, ids[id], "IDs must not repeat")
		ids[id] = true
	}
}

// Whether the address is known, the actor resolves, or the mail server is down, the caller sees the same page.
// Only a badly formed identifier is different, and that depends on its format alone.
func TestGuestSignin_AnswersAreUniform(t *testing.T) {

	routes := newGuestRoutes(t, true)

	// Make "known@example.test" an existing Identity
	routes.requestCode("known@example.test", "")
	token := routes.mail.guestCodeFromMail(t)
	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "").Code)

	known := routes.requestCode("known@example.test", "10.0.0.1")
	unknown := routes.requestCode("nobody@example.test", "10.0.0.2")

	require.Equal(t, http.StatusOK, known.Code)
	require.Equal(t, known.Code, unknown.Code)
	require.Equal(t, known.Body.String(), unknown.Body.String())

	// A fediverse handle that cannot be resolved
	handle := routes.requestCode("@ghost@does-not-exist.invalid", "10.0.0.3")
	require.Equal(t, known.Code, handle.Code)
	require.Equal(t, known.Body.String(), handle.Body.String())

	// Malformed identifiers fail the same way, and always on format
	for _, bad := range []string{"", "not an address", "@", "@@@", strings.Repeat("a", guestCodeMaxIdentifier+1) + "@example.test"} {
		response := routes.requestCode(bad, "10.0.0.4")
		require.Equal(t, http.StatusBadRequest, response.Code, "identifier %q", bad)
	}
}

// A mail server that is down does not change what the caller is told
func TestGuestSignin_SendFailureIsNotReported(t *testing.T) {

	working := newGuestRoutes(t, true)
	good := working.requestCode("reader@example.test", "")

	broken := newGuestRoutes(t, false)
	bad := broken.requestCode("reader@example.test", "")

	require.Equal(t, http.StatusOK, bad.Code)
	require.Equal(t, good.Code, bad.Code)
	require.Equal(t, good.Body.String(), bad.Body.String())
}

// One address can be sent only a few codes per window, however it is written, and the wait ends
func TestGuestSignin_LimitsEachAddress(t *testing.T) {

	routes := newGuestRoutes(t, true)

	// Different clients each time, so only the address is being counted
	for index := range guestCodesPerAddress {
		response := routes.requestCode("Reader@Example.test", "10.0.1."+string(rune('1'+index)))
		require.Equal(t, http.StatusOK, response.Code)
	}

	for range guestCodesPerAddress {
		routes.mail.guestCodeFromMail(t)
	}

	// The same address in another spelling is the same address
	for index, spelling := range []string{"reader@example.test", "READER@EXAMPLE.TEST", " Reader <reader@example.test> "} {
		response := routes.requestCode(spelling, "10.0.2."+string(rune('1'+index)))
		require.Equal(t, http.StatusTooManyRequests, response.Code, spelling)
		require.NotEmpty(t, response.Header().Get("Retry-After"), spelling)
	}

	routes.mail.requireNoMail(t)

	// Another address is not affected
	require.Equal(t, http.StatusOK, routes.requestCode("someone.else@example.test", "10.0.3.1").Code)
	routes.mail.guestCodeFromMail(t)

	// After the window the address may be sent codes again
	routes.now.Advance(guestCodeWindow + time.Second)
	require.Equal(t, http.StatusOK, routes.requestCode("reader@example.test", "10.0.3.2").Code)
	routes.mail.guestCodeFromMail(t)
}

// One client can ask for only so many codes in a window, whichever addresses it tries, and others are unaffected
func TestGuestSignin_LimitsEachClient(t *testing.T) {

	routes := newGuestRoutes(t, true)

	for index := range guestCodesPerClient {
		response := routes.requestCode("person"+string(rune('a'+index))+"@example.test", "198.51.100.7")
		require.Equal(t, http.StatusOK, response.Code, "request %d", index)
	}

	refused := routes.requestCode("onemore@example.test", "198.51.100.7")
	require.Equal(t, http.StatusTooManyRequests, refused.Code)
	require.NotEmpty(t, refused.Header().Get("Retry-After"))

	// A refused client does not use up the allowance of the address it tried
	other := routes.requestCode("onemore@example.test", "198.51.100.8")
	require.Equal(t, http.StatusOK, other.Code)

	// A header that names another client changes nothing: only the connecting address counts by default
	request := httptest.NewRequest(http.MethodPost, "/@guest/signin", strings.NewReader("identifier=spoof%40example.test"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("X-Forwarded-For", "203.0.113.99")
	request.Host = routes.test.Hostname
	request.RemoteAddr = "198.51.100.7:5000"
	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)
	require.Equal(t, http.StatusTooManyRequests, recorder.Code)
}

// The identifier form, used by signed-in guests, shares the same limits
func TestGuestSignin_IdentifierFlowIsLimited(t *testing.T) {

	routes := newGuestRoutes(t, true)

	e := echo.New()
	e.POST("/@guest/identifier", WithFactory(routes.test.Server, func(ctx *steranko.Context, factory *service.Factory, session data.Session) error {
		identity := model.NewIdentity()
		return PostIdentityIdentifier(ctx, factory, session, &identity)
	}))

	post := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/@guest/identifier", strings.NewReader(url.Values{"identifierType": {model.IdentifierTypeEmail}, "identifier": {"added@example.test"}}.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Host = routes.test.Hostname
		recorder := httptest.NewRecorder()
		e.ServeHTTP(recorder, request)
		return recorder
	}

	for range guestCodesPerAddress {
		require.Equal(t, http.StatusSeeOther, post().Code)
		routes.mail.guestCodeFromMail(t)
	}

	limited := post()
	require.Equal(t, http.StatusOK, limited.Code)
	require.Contains(t, limited.Body.String(), "Too many signin codes")
	routes.mail.requireNoMail(t)
}

// The page Stripe sends buyers back to sends a claim code, and cannot be used to send more than the limit
func TestGuestSignin_CheckoutClaimIsLimited(t *testing.T) {

	routes := newGuestRoutes(t, true)

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	privilege := model.NewPrivilege()
	privilege.IdentifierType = model.IdentifierTypeEmail
	privilege.IdentifierValue = "buyer@example.test"

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = routes.test.Hostname
	ctx := echo.New().NewContext(request, httptest.NewRecorder())

	for range guestCodesPerAddress {
		require.NoError(t, sendCheckoutClaimCode(ctx, routes.test.Domain, session, &privilege, "/@writer/essay"))
		routes.mail.guestCodeFromMail(t)
	}

	// Reloading the return link more than that sends nothing, and is not an error
	require.NoError(t, sendCheckoutClaimCode(ctx, routes.test.Domain, session, &privilege, "/@writer/essay"))
	routes.mail.requireNoMail(t)
}

// The used-code record is a single document per code, and drops itself after the code would have expired
func TestGuestSignin_UsedCodeRecordExpires(t *testing.T) {

	routes := newGuestRoutes(t, true)

	token := routes.mint(t, mintValid("ttl@example.test"))
	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "").Code)

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	var rows []bson.M
	require.NoError(t, session.Collection("GuestCodeUse").Query(&rows, exp.All()))
	require.Len(t, rows, 1)

	expireAt, ok := rows[0]["expireAt"]
	require.True(t, ok, "the record needs an expireAt for the TTL index to act on")
	require.NotNil(t, expireAt)
}

// doWithCookies is do for a request that carries cookies, such as the one a guest gets by signing in
func (routes guestRoutes) doWithCookies(target string, cookies []*http.Cookie) *httptest.ResponseRecorder {

	request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(url.Values{}.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Host = routes.test.Hostname

	for _, cookie := range cookies {
		request.AddCookie(cookie)
	}

	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)
	return recorder
}

// identityByEmail loads the Identity that holds this email address
func (routes guestRoutes) identityByEmail(t *testing.T, email string) model.Identity {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	identity := model.NewIdentity()
	require.NoError(t, routes.test.Domain.Identity().LoadByIdentifier(session, model.IdentifierTypeEmail, email, &identity))
	return identity
}

// A guest who is already signed in and uses a code for another address keeps their one Identity, which gains the
// new address. No second Identity appears and the cookie is not replaced.
func TestGuestSignin_SignedInGuestAddsTheIdentifier(t *testing.T) {

	routes := newGuestRoutes(t, true)

	first := routes.do(http.MethodPost, "/@guest/signin/"+routes.mint(t, mintValid("first@example.test")), url.Values{}, "")
	require.Equal(t, http.StatusSeeOther, first.Code, first.Body.String())
	cookies := first.Result().Cookies()
	require.NotEmpty(t, cookies)

	original := routes.identityByEmail(t, "first@example.test")

	second := routes.doWithCookies("/@guest/signin/"+routes.mint(t, mintValid("second@example.test")), cookies)
	require.Equal(t, http.StatusSeeOther, second.Code, second.Body.String())
	require.Empty(t, second.Header().Values("Set-Cookie"), "an existing session is kept")

	identities, used := routes.counts(t)
	require.EqualValues(t, 1, identities, "the code joins the guest's Identity instead of making another")
	require.EqualValues(t, 2, used)

	// The Identity holds one email address, so the second code replaced the first
	require.Equal(t, original.IdentityID, routes.identityByEmail(t, "second@example.test").IdentityID)
}

// A code that names an Identity (the "I" claim) changes that Identity even when the browser has no session
func TestGuestSignin_CodeBoundToAnIdentity(t *testing.T) {

	routes := newGuestRoutes(t, true)

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, "/@guest/signin/"+routes.mint(t, mintValid("bound@example.test")), url.Values{}, "").Code)
	bound := routes.identityByEmail(t, "bound@example.test")

	claims := mintValid("changed@example.test")
	claims["I"] = bound.IdentityID.Hex()

	response := routes.do(http.MethodPost, "/@guest/signin/"+routes.mint(t, claims), url.Values{}, "")
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())
	require.Equal(t, bound.IdentityID, routes.identityByEmail(t, "changed@example.test").IdentityID)

	identities, _ := routes.counts(t)
	require.EqualValues(t, 1, identities)
}

// When the sign-in fails before it gives the guest anything, the code is handed back so the same link works on a
// retry. Here the code names an Identity that does not exist, which fails after the code is used.
func TestGuestSignin_FailedSigninReleasesTheCode(t *testing.T) {

	routes := newGuestRoutes(t, true)

	claims := mintValid("retry@example.test")
	claims["I"] = primitive.NewObjectID().Hex()
	token := routes.mint(t, claims)

	for range 2 {
		response := routes.do(http.MethodPost, "/@guest/signin/"+token, url.Values{}, "")
		require.GreaterOrEqual(t, response.Code, 400)
		require.NotEqual(t, http.StatusGone, response.Code, "the failure is not reported as a used code")
		require.Empty(t, response.Header().Values("Set-Cookie"))
	}

	_, used := routes.counts(t)
	require.Zero(t, used, "a failed sign-in must not burn the code")
}
