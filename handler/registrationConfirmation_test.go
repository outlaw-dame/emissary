package handler

import (
	"bytes"
	"errors"
	"html/template"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

func TestRegistrationConfirmationPageRequiresExplicitPost(t *testing.T) {
	var body bytes.Buffer
	require.NoError(t, registrationConfirmationPage.Execute(&body, `x"><script>alert(1)</script>`))
	html := body.String()
	require.Contains(t, html, `method="post" action="/register/complete"`)
	require.Contains(t, html, `name="password"`)
	require.Contains(t, html, `name="password2"`)
	require.Contains(t, html, `name="token"`)
	require.NotContains(t, html, "<script>")
	require.NotContains(t, html, "http://")
	require.NotContains(t, html, "https://")
}

func TestAfterRegistrationCommit(t *testing.T) {
	for _, tc := range []struct {
		name      string
		next      echo.HandlerFunc
		status    int
		redirect  string
		wantError bool
	}{
		{"committed", func(echo.Context) error { return nil }, http.StatusSeeOther, "/signin", false},
		{"rollback", func(echo.Context) error { return errors.New("transaction failed") }, http.StatusOK, "", true},
		{"registration closed", func(ctx echo.Context) error { return ctx.NoContent(http.StatusNotFound) }, http.StatusNotFound, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/register/complete", nil), recorder)
			err := AfterRegistrationCommit(tc.next)(ctx)
			if tc.wantError {
				require.Error(t, err)
				require.False(t, ctx.Response().Committed)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tc.status, recorder.Code)
			require.Equal(t, tc.redirect, recorder.Header().Get("Location"))
			require.Empty(t, recorder.Header().Values("Set-Cookie"))
		})
	}
}

func TestParseRegistrationConfirmationForm(t *testing.T) {
	const valid = "token=rc1.synthetic&password=one%2Btwo&password2=one%2Btwo"
	for _, tc := range []struct {
		name        string
		method      string
		query       string
		contentType string
		body        string
		chunked     bool
		valid       bool
	}{
		{"valid", http.MethodPost, "", "application/x-www-form-urlencoded", valid, false, true},
		{"valid unknown length", http.MethodPost, "", "application/x-www-form-urlencoded", valid, true, true},
		{"query credentials", http.MethodPost, "?token=rc1.synthetic", "application/x-www-form-urlencoded", "password=a&password2=a", false, false},
		{"query collision", http.MethodPost, "?password=other", "application/x-www-form-urlencoded", valid, false, false},
		{"wrong method", http.MethodGet, "", "application/x-www-form-urlencoded", valid, false, false},
		{"wrong type", http.MethodPost, "", "application/json", valid, false, false},
		{"duplicate token", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "&token=other", false, false},
		{"duplicate password", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "&password=other", false, false},
		{"malformed escape", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "%ZZ", false, false},
		{"missing password", http.MethodPost, "", "application/x-www-form-urlencoded", "token=rc1.synthetic&password2=a", false, false},
		{"empty password", http.MethodPost, "", "application/x-www-form-urlencoded", "token=rc1.synthetic&password=&password2=a", false, false},
		{"unexpected field", http.MethodPost, "", "application/x-www-form-urlencoded", valid + "&extra=1", false, false},
		{"oversize", http.MethodPost, "", "application/x-www-form-urlencoded", valid + strings.Repeat("a", maxRegistrationConfirmationFormBytes), false, false},
		{"oversize unknown length", http.MethodPost, "", "application/x-www-form-urlencoded", valid + strings.Repeat("a", maxRegistrationConfirmationFormBytes), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(tc.method, "/register/complete"+tc.query, strings.NewReader(tc.body))
			req.Header.Set("Content-Type", tc.contentType)
			if tc.chunked {
				req.ContentLength = -1
			}
			recorder := httptest.NewRecorder()
			token, password, confirmation, err := parseRegistrationConfirmationForm(recorder, req)
			if !tc.valid {
				require.Error(t, err)
				require.Empty(t, token)
				require.Empty(t, password)
				require.Empty(t, confirmation)
				return
			}
			require.NoError(t, err)
			require.Equal(t, "rc1.synthetic", token)
			require.Equal(t, "one+two", password)
			require.Equal(t, password, confirmation)

			// A transaction retry must reuse the successful parse, not an exhausted body.
			againToken, againPassword, againConfirmation, err := parseRegistrationConfirmationForm(recorder, req)
			require.NoError(t, err)
			require.Equal(t, token, againToken)
			require.Equal(t, password, againPassword)
			require.Equal(t, confirmation, againConfirmation)
		})
	}
}

// authorizePath is the consent request the qwerty. app sends, with the client it ships in pwa/oauth/client.json.
// The app is served from the same origin as Emissary, under /app/.
const authorizePath = "/oauth/authorize?client_id=https%3A%2F%2Fqwerty.social%2Fapp%2Foauth%2Fclient.json&code_challenge=abc&code_challenge_method=S256&redirect_uri=https%3A%2F%2Fqwerty.social%2Fapp%2FOnboarding.dc.html&response_type=code&scope=read+write&state=xyz"

func TestRegistrationReturnPath(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		want  string
	}{
		{"authorize with query", authorizePath, authorizePath},
		{"plain path", "/@me", "/@me"},
		// Any same-site path is allowed on purpose, not only /oauth/authorize
		{"profile", "/@alice", "/@alice"},
		{"stream with query", "/some-stream?view=list", "/some-stream?view=list"},
		{"the app", "/app/AniF7v4.dc.html", "/app/AniF7v4.dc.html"},
		{"longer authorize-like path", "/oauth/authorizex", "/oauth/authorizex"},
		{"empty", "", ""},
		{"absolute url", "https://evil.example/x", ""},
		{"same host absolute url", "https://qwerty.social/oauth/authorize?a=b", ""},
		{"protocol relative", "//evil.example/x", ""},
		{"slash backslash", "/\\evil.example", ""},
		{"backslash later", "/oauth\\authorize", ""},
		{"leading backslash", "\\\\evil.example", ""},
		{"encoded protocol relative", "/%2f%2fevil.example", ""},
		{"encoded protocol relative upper", "/%2F/evil.example", ""},
		{"encoded backslash", "/%5cevil.example", ""},
		{"encoded backslash upper", "/%5Cevil.example", ""},
		{"double slash encoded in path", "%2f%2fevil.example", ""},
		{"javascript scheme", "javascript:alert(1)", ""},
		{"javascript after slash", "/javascript:alert(1)//", "/javascript:alert(1)//"},
		{"data scheme", "data:text/html,x", ""},
		{"no leading slash", "oauth/authorize", ""},
		{"tab", "/\t/evil.example", ""},
		{"newline", "/ok\nSet-Cookie: x=1", ""},
		{"carriage return", "/ok\rx", ""},
		{"nul", "/ok\x00", ""},
		{"encoded newline", "/ok%0d%0aSet-Cookie:x", ""},
		{"delete char", "/ok\x7f", ""},
		{"bad escape", "/ok%zz", ""},
		{"fragment", "/ok#frag", ""},
		{"sign in loop", "/signin?next=/x", ""},
		{"sign out loop", "/signout", ""},
		{"too long", "/" + strings.Repeat("a", maxReturnPathLength), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, registrationReturnPath(tc.input))
		})
	}
}

func FuzzRegistrationReturnPath(f *testing.F) {
	f.Add(authorizePath)
	f.Add("//evil.example")
	f.Add("/\\evil.example")
	f.Add("/%2f%2fevil.example")
	f.Fuzz(func(t *testing.T, value string) {
		got := registrationReturnPath(value)
		if got == "" {
			return
		}
		require.Equal(t, value, got)
		require.True(t, strings.HasPrefix(got, "/"))
		require.False(t, strings.HasPrefix(got, "//"))
		require.NotContains(t, got, "\\")
		target, err := url.Parse(got)
		require.NoError(t, err)
		require.Empty(t, target.Host)
		require.Empty(t, target.Scheme)
	})
}

// completeRedirect runs AfterRegistrationCommit as if PostCompleteRegistration had stored next.  Pass a
// model.RegistrationTxn to go through rememberRegistrationNext, or any other value to set the raw key.
func completeRedirect(t *testing.T, next any) string {
	t.Helper()
	recorder := httptest.NewRecorder()
	ctx := echo.New().NewContext(httptest.NewRequest(http.MethodPost, "/register/complete", nil), recorder)
	err := AfterRegistrationCommit(func(ctx echo.Context) error {
		if txn, ok := next.(model.RegistrationTxn); ok {
			rememberRegistrationNext(ctx, txn)
		} else if next != nil {
			ctx.Set(registrationNextKey, next)
		}
		return nil
	})(ctx)
	require.NoError(t, err)
	require.Equal(t, http.StatusSeeOther, recorder.Code)
	return recorder.Header().Get("Location")
}

// A member who signs up from the OAuth consent flow must end up back on /oauth/authorize with the
// original query, after one sign-in.
func TestRegistrationReturnsToAuthorize(t *testing.T) {

	// The path survives the sealed confirmation token
	key := strings.Repeat("ab", 32)
	now := time.Now()
	txn := model.NewRegistrationTxn()
	txn.Username = "new_member"
	txn.DisplayName = "New Member"
	txn.EmailAddress = "new@example.invalid"
	txn.Next = registrationReturnPath(authorizePath)
	token, err := txn.SealConfirmation(key, "domain-a", now)
	require.NoError(t, err)
	opened, err := model.OpenRegistrationConfirmation(token, key, "domain-a", now.Add(time.Minute))
	require.NoError(t, err)

	// Completing the account sends them to sign in, carrying the path
	location := completeRedirect(t, opened)
	parsed, err := url.Parse(location)
	require.NoError(t, err)
	require.Equal(t, "/signin", parsed.Path)
	signinNext := parsed.Query().Get("next")
	require.Equal(t, authorizePath, signinNext)

	// And signing in sends them on to the consent screen with every parameter intact
	require.Equal(t, authorizePath, calcNextURL(signinNext))
}

func TestAfterRegistrationCommitIgnoresUnsafeReturnPath(t *testing.T) {
	for _, next := range []any{"//evil.example", "https://evil.example/", "/\\evil.example", "/signin", "", 42, nil} {
		require.Equal(t, "/signin", completeRedirect(t, next), "next=%v", next)
	}
}

// postRegisterForm builds the request the sign-up form sends
func postRegisterForm(values url.Values) echo.Context {
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(values.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return echo.New().NewContext(req, httptest.NewRecorder())
}

func TestBindRegistrationTxnKeepsOnlyASafeReturnPath(t *testing.T) {
	base := url.Values{"displayName": {"New Member"}, "emailAddress": {"new@example.invalid"}, "username": {"new_member"}}

	for _, tc := range []struct{ name, next, want string }{
		{"authorize path", authorizePath, authorizePath},
		{"absent", "", ""},
		{"other site", "https://evil.example/", ""},
		{"protocol relative", "//evil.example", ""},
		{"backslash", "/\\evil.example", ""},
		{"sign in loop", "/signin", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			form := url.Values{}
			for k, v := range base {
				form[k] = v
			}
			if tc.next != "" {
				form.Set("next", tc.next)
			}
			txn, err := bindRegistrationTxn(postRegisterForm(form))
			require.NoError(t, err)
			require.Equal(t, tc.want, txn.Next)
			require.Equal(t, "new_member", txn.Username)
			require.NotEmpty(t, txn.UserID)
		})
	}

	// A next that rides in the query string instead of the form body is not trusted
	req := httptest.NewRequest(http.MethodPost, "/register?next=%2Foauth%2Fauthorize", strings.NewReader(base.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	txn, err := bindRegistrationTxn(echo.New().NewContext(req, httptest.NewRecorder()))
	require.NoError(t, err)
	require.Empty(t, txn.Next)
}

// The whole path, in the order the handlers run it: the form, the sealed email token, the confirmation
// step, and the redirect after commit.
func TestRegistrationReturnPathSurvivesFormTokenAndRedirect(t *testing.T) {
	key := strings.Repeat("cd", 32)
	now := time.Now()

	txn, err := bindRegistrationTxn(postRegisterForm(url.Values{
		"displayName": {"New Member"}, "emailAddress": {"new@example.invalid"}, "username": {"new_member"}, "next": {authorizePath},
	}))
	require.NoError(t, err)
	token, err := txn.SealConfirmation(key, "domain-a", now)
	require.NoError(t, err)
	opened, err := model.OpenRegistrationConfirmation(token, key, "domain-a", now.Add(time.Minute))
	require.NoError(t, err)

	location := completeRedirect(t, opened)
	require.Equal(t, "/signin?next="+url.QueryEscape(authorizePath), location)

	// A sign-up that never carried a path still ends at the plain sign-in page
	plain, err := bindRegistrationTxn(postRegisterForm(url.Values{"displayName": {"A"}, "emailAddress": {"a@example.invalid"}}))
	require.NoError(t, err)
	require.Equal(t, "/signin", completeRedirect(t, plain))
}

// The three templates carry the return path.  Their markup is checked as text, then the same fragments
// are rendered the way the server does (html/template), to see that a hostile value cannot break out.
func TestRegistrationTemplatesCarryReturnPath(t *testing.T) {
	const field = `<input type="hidden" name="next" value="{{.QueryParam ` + "`next`" + `}}">`
	const signinLink = `<a href="/signin{{with .QueryParam ` + "`next`" + `}}?next={{.}}{{end}}">`
	const registerLink = `<a href="/register{{with .QueryParam ` + "`next`" + `}}?next={{.}}{{end}}" class="button">`

	for file, wants := range map[string][]string{
		"../_embed/templates/registration-simple/view.html":      {field, signinLink},
		"../_embed/templates/registration-invite-code/view.html": {field, signinLink},
		"../_embed/templates/theme-global/user-signin.html":      {registerLink},
	} {
		body, err := os.ReadFile(file)
		require.NoError(t, err)
		for _, want := range wants {
			require.Contains(t, string(body), want, file)
		}
	}

	hostile := `/oauth/authorize?a=1&b="><script>alert(1)</script>`
	for _, fragment := range []string{field, signinLink + "x</a>", registerLink + "x</a>"} {
		tmpl, err := template.New("t").Parse(fragment)
		require.NoError(t, err)
		var out bytes.Buffer
		require.NoError(t, tmpl.Execute(&out, queryStub{hostile}))
		require.NotContains(t, out.String(), "<script>")
		require.Equal(t, 1, strings.Count(out.String(), "<a ")+strings.Count(out.String(), "<input "))
	}

	// The real value survives intact inside a link, so the consent query comes back whole
	var out bytes.Buffer
	tmpl := template.Must(template.New("t").Parse(signinLink + "x</a>"))
	require.NoError(t, tmpl.Execute(&out, queryStub{authorizePath}))
	href := regexpHref(t, out.String())
	parsed, err := url.Parse(href)
	require.NoError(t, err)
	require.Equal(t, "/signin", parsed.Path)
	require.Equal(t, authorizePath, parsed.Query().Get("next"))
}

type queryStub struct{ next string }

func (q queryStub) QueryParam(string) string { return q.next }

func regexpHref(t *testing.T, html string) string {
	t.Helper()
	start := strings.Index(html, `href="`)
	require.GreaterOrEqual(t, start, 0)
	rest := html[start+len(`href="`):]
	return strings.ReplaceAll(rest[:strings.Index(rest, `"`)], "&amp;", "&")
}
