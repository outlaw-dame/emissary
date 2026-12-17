package handler

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/internal/testserver"
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// fakeStripe stands in for api.stripe.com. Like the real API it hands back the same account for a repeated
// Idempotency-Key, and a request without one gets a brand new account, which is what the tests look for.
type fakeStripe struct {
	lock         sync.Mutex
	calls        int
	accountCalls int
	accounts     map[string]string // idempotency key -> account ID
	created      int               // distinct Stripe accounts that exist
	failAccounts int               // how many upcoming account creations answer with a 500
	linkURL      string
}

func newFakeStripe(t *testing.T) *fakeStripe {

	t.Helper()

	fake := &fakeStripe{accounts: map[string]string{}, linkURL: "https://connect.stripe.com/setup/e/test"}

	server := httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {

		fake.lock.Lock()
		defer fake.lock.Unlock()

		fake.calls++
		response.Header().Set("Content-Type", "application/json")

		switch request.URL.Path {

		case "/v1/accounts":
			fake.accountCalls++

			if fake.failAccounts > 0 {
				fake.failAccounts--
				response.WriteHeader(http.StatusInternalServerError)
				_, _ = response.Write([]byte(`{"error":{"message":"try later"}}`))
				return
			}

			key := request.Header.Get("Idempotency-Key")
			id, seen := fake.accounts[key]

			if !seen || key == "" {
				fake.created++
				id = "acct_" + primitive.NewObjectID().Hex()
				fake.accounts[key] = id
			}

			_, _ = response.Write([]byte(`{"id":"` + id + `"}`))

		case "/v1/account_links":
			_, _ = response.Write([]byte(`{"url":"` + fake.linkURL + `"}`))

		default:
			response.WriteHeader(http.StatusNotFound)
		}
	}))

	t.Cleanup(server.Close)

	previous := stripeAPI
	stripeAPI.base = server.URL
	stripeAPI.allowPrivateIPs = true
	t.Cleanup(func() { stripeAPI = previous })

	return fake
}

func (fake *fakeStripe) snapshot() (calls int, accounts int) {
	fake.lock.Lock()
	defer fake.lock.Unlock()
	return fake.calls, fake.created
}

// stripeRoutes is a real domain with the Stripe Connect routes that server.go registers
type stripeRoutes struct {
	echo   *echo.Echo
	test   testserver.Server
	stripe *fakeStripe
}

func newStripeRoutes(t *testing.T) stripeRoutes {

	t.Helper()

	test := testserver.New(t, "stripetest", nil)
	fake := newFakeStripe(t)

	session, cancel, err := test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	connection := model.NewConnection()
	connection.ProviderID = model.ConnectionProviderStripeConnect
	connection.Type = model.ConnectionTypeUserPayment
	connection.Active = true
	connection.Data.SetString("liveMode", "TEST")
	connection.Vault.SetString("restrictedKey", "rk_test_123")
	require.NoError(t, test.Domain.Connection().Save(session, &connection, "test"))

	// Load the same themes a running server does, so the confirm page really renders
	for _, name := range []string{"global", "default"} {
		folder := "../_embed/templates/theme-" + name
		definition, err := os.ReadFile(folder + "/theme.hjson")
		require.NoError(t, err)
		require.NoError(t, test.Domain.Theme().Add(name, os.DirFS(folder), definition))
	}
	test.Domain.Theme().Publish()

	e := echo.New()
	e.HTTPErrorHandler = func(err error, ctx echo.Context) {
		if ctx.Response().Committed {
			return
		}
		t.Logf("%s %s: %v", ctx.Request().Method, ctx.Request().URL.Path, derp.RootMessage(err))
		_ = ctx.NoContent(derp.ErrorCode(err))
	}
	e.GET("/.stripe-connect/connect", WithAuthenticatedUser(test.Server, GetStripeConnect))
	e.HEAD("/.stripe-connect/connect", WithAuthenticatedUser(test.Server, GetStripeConnect))
	e.POST("/.stripe-connect/connect", WithAuthenticatedUser(test.Server, PostStripeConnect))

	return stripeRoutes{echo: e, test: test, stripe: fake}
}

// newMember saves a User and returns a signed-in request header for them
func (routes stripeRoutes) newMember(t *testing.T, username string) (model.User, string) {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	user := model.NewUser()
	user.Username = username
	user.DisplayName = username
	user.EmailAddress = username + "@example.test"
	require.NoError(t, routes.test.Domain.User().Save(session, &user, "test"))

	authorization := model.NewAuthorization()
	authorization.UserID = user.UserID
	authorization.Revalidate = time.Now().Unix()

	token, err := routes.test.Domain.Steranko(session).CreateJWT(&authorization)
	require.NoError(t, err)

	return user, "Bearer " + token
}

func (routes stripeRoutes) do(method string, bearer string, form url.Values) *httptest.ResponseRecorder {
	return routes.doAt("/.stripe-connect/connect", method, bearer, form)
}

func (routes stripeRoutes) doAt(target string, method string, bearer string, form url.Values) *httptest.ResponseRecorder {

	var request *http.Request

	if method == http.MethodPost {
		request = httptest.NewRequest(method, target, strings.NewReader(form.Encode()))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	} else {
		request = httptest.NewRequest(method, target, nil)
	}

	request.Host = routes.test.Hostname

	if bearer != "" {
		request.Header.Set("Authorization", bearer)
	}

	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)
	return recorder
}

// merchantAccountsOf lists every MerchantAccount of the User, deleted or not
func (routes stripeRoutes) merchantAccountsOf(t *testing.T, userID primitive.ObjectID) []model.MerchantAccount {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	result, err := routes.test.Domain.MerchantAccount().Query(session, exp.Equal("userId", userID))
	require.NoError(t, err)
	return result
}

func (routes stripeRoutes) countMerchantAccounts(t *testing.T) int64 {

	t.Helper()

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	count, err := routes.test.Domain.MerchantAccount().Count(session, exp.All())
	require.NoError(t, err)
	return count
}

// GET only shows a confirm page. However often it is fetched, nothing is written and Stripe is never called.
func TestStripeConnect_GetHasNoSideEffects(t *testing.T) {

	routes := newStripeRoutes(t)
	_, bearer := routes.newMember(t, "alice")

	for range 3 {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			response := routes.do(method, bearer, nil)
			require.Equal(t, http.StatusOK, response.Code)
			require.Empty(t, response.Header().Get("Location"))
		}
	}

	// The page is a form that posts back to the same route, and nothing else
	page := routes.do(http.MethodGet, bearer, nil).Body.String()
	require.Contains(t, page, `<form method="post" action="/.stripe-connect/connect">`)
	require.NotContains(t, page, `name="merchantAccountId"`)

	// A refresh link carries its account ID through, escaped
	page = routes.doAt("/.stripe-connect/connect?merchantAccountId="+url.QueryEscape(`abc"><script>x`), http.MethodGet, bearer, nil).Body.String()
	require.Contains(t, page, `name="merchantAccountId"`)
	require.NotContains(t, page, `<script>x`)

	calls, accounts := routes.stripe.snapshot()
	require.Zero(t, calls, "GET must not reach Stripe")
	require.Zero(t, accounts)
	require.Zero(t, routes.countMerchantAccounts(t), "GET must not create a MerchantAccount")
}

// Someone who is not signed in cannot start anything
func TestStripeConnect_AnonymousIsRefused(t *testing.T) {

	routes := newStripeRoutes(t)

	response := routes.do(http.MethodPost, "", url.Values{})

	require.Equal(t, http.StatusUnauthorized, response.Code)
	calls, _ := routes.stripe.snapshot()
	require.Zero(t, calls)
	require.Zero(t, routes.countMerchantAccounts(t))
}

// One POST makes one MerchantAccount and one Stripe account, and sends the member to Stripe
func TestStripeConnect_PostCreatesOneAccount(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, bearer := routes.newMember(t, "alice")

	response := routes.do(http.MethodPost, bearer, url.Values{})

	require.Equal(t, http.StatusSeeOther, response.Code)
	require.Equal(t, "https://connect.stripe.com/setup/e/test", response.Header().Get("Location"))

	accounts := routes.merchantAccountsOf(t, alice.UserID)
	require.Len(t, accounts, 1)
	require.Equal(t, model.ConnectionProviderStripeConnect, accounts[0].Type)
	require.False(t, accounts[0].LiveMode)
	require.NotEmpty(t, accounts[0].Plaintext.GetString("accountId"))

	_, created := routes.stripe.snapshot()
	require.Equal(t, 1, created)
}

// Pressing the button again, or ten times at once, still leaves one of each
func TestStripeConnect_RepeatedAndConcurrentPostsMakeOneAccount(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, bearer := routes.newMember(t, "alice")

	for range 2 {
		require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bearer, url.Values{}).Code)
	}

	var wait sync.WaitGroup
	codes := make([]int, 10)

	for index := range codes {
		wait.Add(1)
		go func() {
			defer wait.Done()
			codes[index] = routes.do(http.MethodPost, bearer, url.Values{}).Code
		}()
	}

	wait.Wait()

	for _, code := range codes {
		require.Equal(t, http.StatusSeeOther, code)
	}

	require.Len(t, routes.merchantAccountsOf(t, alice.UserID), 1)
	_, created := routes.stripe.snapshot()
	require.Equal(t, 1, created, "every attempt must share one Stripe account")
}

// Ten requests at once for a brand new User race to create the very first account
func TestStripeConnect_ConcurrentFirstPostsMakeOneAccount(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, bearer := routes.newMember(t, "alice")

	var wait sync.WaitGroup
	codes := make([]int, 10)

	for index := range codes {
		wait.Add(1)
		go func() {
			defer wait.Done()
			codes[index] = routes.do(http.MethodPost, bearer, url.Values{}).Code
		}()
	}

	wait.Wait()
	t.Logf("status codes: %v", codes)

	// Whatever a racing request answers, nothing may be duplicated
	require.Len(t, routes.merchantAccountsOf(t, alice.UserID), 1)
	_, created := routes.stripe.snapshot()
	require.Equal(t, 1, created)

	// And the member can simply press the button again
	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bearer, url.Values{}).Code)
	require.Len(t, routes.merchantAccountsOf(t, alice.UserID), 1)
}

// Each member gets an account of their own
func TestStripeConnect_EachMemberGetsTheirOwn(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, aliceBearer := routes.newMember(t, "alice")
	bob, bobBearer := routes.newMember(t, "bob")

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, aliceBearer, url.Values{}).Code)
	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bobBearer, url.Values{}).Code)

	aliceAccounts := routes.merchantAccountsOf(t, alice.UserID)
	bobAccounts := routes.merchantAccountsOf(t, bob.UserID)
	require.Len(t, aliceAccounts, 1)
	require.Len(t, bobAccounts, 1)
	require.NotEqual(t, aliceAccounts[0].MerchantAccountID, bobAccounts[0].MerchantAccountID)
	require.NotEqual(t, aliceAccounts[0].Plaintext.GetString("accountId"), bobAccounts[0].Plaintext.GetString("accountId"))

	_, created := routes.stripe.snapshot()
	require.Equal(t, 2, created)
}

// A refresh link must belong to the signed-in member. Someone else's ID, or nonsense, is "not found" and
// never reaches Stripe.
func TestStripeConnect_RefreshOnlyForTheOwner(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, aliceBearer := routes.newMember(t, "alice")
	bob, bobBearer := routes.newMember(t, "bob")

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bobBearer, url.Values{}).Code)
	bobsAccount := routes.merchantAccountsOf(t, bob.UserID)[0]

	callsBefore, _ := routes.stripe.snapshot()

	for _, id := range []string{bobsAccount.MerchantAccountID.Hex(), primitive.NewObjectID().Hex(), "not-an-id"} {
		response := routes.do(http.MethodPost, aliceBearer, url.Values{"merchantAccountId": {id}})
		require.Equal(t, http.StatusNotFound, response.Code, id)
		require.Empty(t, response.Header().Get("Location"), id)
	}

	callsAfter, created := routes.stripe.snapshot()
	require.Equal(t, callsBefore, callsAfter, "a refused refresh must not reach Stripe")
	require.Equal(t, 1, created)
	require.Empty(t, routes.merchantAccountsOf(t, alice.UserID), "and it must not create anything for the caller")

	// The owner can refresh their own, and it reuses their account
	response := routes.do(http.MethodPost, bobBearer, url.Values{"merchantAccountId": {bobsAccount.MerchantAccountID.Hex()}})
	require.Equal(t, http.StatusSeeOther, response.Code)
	require.Len(t, routes.merchantAccountsOf(t, bob.UserID), 1)
	_, created = routes.stripe.snapshot()
	require.Equal(t, 1, created)
}

// When Stripe fails after the MerchantAccount exists, trying again finishes the job without a second account
func TestStripeConnect_RetryAfterAStripeFailure(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, bearer := routes.newMember(t, "alice")

	routes.stripe.failAccounts = 1

	require.Equal(t, http.StatusInternalServerError, routes.do(http.MethodPost, bearer, url.Values{}).Code)

	_, created := routes.stripe.snapshot()
	require.Zero(t, created)

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bearer, url.Values{}).Code)

	accounts := routes.merchantAccountsOf(t, alice.UserID)
	require.Len(t, accounts, 1)
	require.NotEmpty(t, accounts[0].Plaintext.GetString("accountId"))
	_, created = routes.stripe.snapshot()
	require.Equal(t, 1, created)
}

// If Stripe made the account but this server never saved its ID (a crash, a lost write), the next
// attempt must be handed the same Stripe account, not a second one
func TestStripeConnect_LostAccountIDGetsTheSameStripeAccount(t *testing.T) {

	routes := newStripeRoutes(t)
	alice, bearer := routes.newMember(t, "alice")

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bearer, url.Values{}).Code)

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	// Forget the Stripe account ID, as if the save after creating it had been lost
	merchantAccount := routes.merchantAccountsOf(t, alice.UserID)[0]
	merchantAccount.Plaintext.SetString("accountId", "")
	require.NoError(t, routes.test.Domain.MerchantAccount().Save(session, &merchantAccount, "test"))

	require.Equal(t, http.StatusSeeOther, routes.do(http.MethodPost, bearer, url.Values{}).Code)

	accounts := routes.merchantAccountsOf(t, alice.UserID)
	require.Len(t, accounts, 1)
	require.NotEmpty(t, accounts[0].Plaintext.GetString("accountId"))

	_, created := routes.stripe.snapshot()
	require.Equal(t, 1, created, "the retry must reuse the Stripe account")
}

// The browser is only ever sent to a page on stripe.com
func TestStripeConnect_RefusesToRedirectElsewhere(t *testing.T) {

	routes := newStripeRoutes(t)
	_, bearer := routes.newMember(t, "alice")

	routes.stripe.linkURL = "https://evil.example/setup"

	response := routes.do(http.MethodPost, bearer, url.Values{})
	require.Equal(t, http.StatusInternalServerError, response.Code)
	require.Empty(t, response.Header().Get("Location"))
}

func TestIsStripeURL(t *testing.T) {

	for _, good := range []string{"https://connect.stripe.com/setup/e/x", "https://stripe.com/a", "https://CONNECT.STRIPE.COM/x"} {
		require.True(t, isStripeURL(good), good)
	}

	for _, bad := range []string{"", "http://connect.stripe.com/x", "https://evil.example/", "https://stripe.com.evil.example/", "https://notstripe.com/", "//connect.stripe.com/x", "javascript:alert(1)", "https://connect.stripe.com@evil.example/"} {
		require.False(t, isStripeURL(bad), bad)
	}
}
