package handler

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/config"
	"github.com/EmissarySocial/emissary/internal/testserver"
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"github.com/labstack/echo/v4"
	"github.com/stretchr/testify/require"
)

// The tests in this file drive the real sign-up routes against a real domain: the same handlers and wrappers
// that server.go registers, the real services and database, and a throwaway SMTP server standing in for the
// mail provider.  They exist because the unit tests call the helpers directly, so removing a helper from
// PostRegister or PostCompleteRegistration left every one of them green.

// signupMail is a throwaway SMTP server that keeps every message it is given
type signupMail struct {
	listener net.Listener
	lock     sync.Mutex
	messages []string
}

// newSignupMail starts the server on a free local port and stops it when the test ends
func newSignupMail(t *testing.T) *signupMail {

	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)

	mail := &signupMail{listener: listener}
	t.Cleanup(func() { _ = listener.Close() })

	go func() {
		for {
			connection, err := listener.Accept()
			if err != nil {
				return
			}
			go mail.serve(connection)
		}
	}()

	return mail
}

// port returns the port the server listens on
func (mail *signupMail) port(t *testing.T) int {
	t.Helper()
	port, err := strconv.Atoi(strings.TrimPrefix(mail.listener.Addr().String(), "127.0.0.1:"))
	require.NoError(t, err)
	return port
}

// serve speaks just enough SMTP for one sender
func (mail *signupMail) serve(connection net.Conn) {

	defer func() { _ = connection.Close() }()
	_ = connection.SetDeadline(time.Now().Add(30 * time.Second))

	reader := bufio.NewReader(connection)
	reply := func(line string) { _, _ = io.WriteString(connection, line+"\r\n") }

	reply("220 localhost ready")

	for {
		line, err := reader.ReadString('\n')
		if err != nil {
			return
		}

		switch command := strings.ToUpper(strings.TrimSpace(line)); {

		case strings.HasPrefix(command, "EHLO"), strings.HasPrefix(command, "HELO"):
			reply("250 localhost")

		case command == "DATA":
			reply("354 go ahead")

			var body strings.Builder
			for {
				text, err := reader.ReadString('\n')
				if err != nil {
					return
				}
				if text == ".\r\n" {
					break
				}
				body.WriteString(text)
			}

			mail.lock.Lock()
			mail.messages = append(mail.messages, body.String())
			mail.lock.Unlock()
			reply("250 queued")

		case command == "QUIT":
			reply("221 bye")
			return

		default:
			reply("250 ok")
		}
	}
}

// confirmationToken waits for the next welcome email, takes it off the queue, and returns the token in its
// link.  The email is quoted-printable, so lines are joined and "=3D" is turned back into "=" first.
func (mail *signupMail) confirmationToken(t *testing.T) string {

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
	}, 10*time.Second, 50*time.Millisecond, "the welcome email never arrived")

	message = strings.ReplaceAll(message, "=\r\n", "")
	message = strings.ReplaceAll(message, "=3D", "=")

	found := regexp.MustCompile(`/register/complete\?token=(rc1\.[A-Za-z0-9_-]+)`).FindStringSubmatch(message)
	require.Len(t, found, 2, "the welcome email carries no confirmation link")

	return found[1]
}

// signupRoutes is a real domain with the sign-up routes that server.go registers
type signupRoutes struct {
	echo *echo.Echo
	test testserver.Server
	mail *signupMail
}

// newSignupRoutes boots a domain that has the simple sign-up form, the welcome email and an SMTP server
func newSignupRoutes(t *testing.T) signupRoutes {

	t.Helper()

	mail := newSignupMail(t)

	test := testserver.New(t, "signuptest", func(domain *config.Domain) {
		domain.SMTPConnection = config.SMTPConnection{Hostname: "127.0.0.1", Port: mail.port(t)}
		domain.Owner = config.Owner{DisplayName: "Test Owner", EmailAddress: "owner@example.invalid"}
	})

	// Load the same definitions a running server loads from its theme folder
	templates := "../_embed/templates/"

	definition, err := os.ReadFile(templates + "email-user-welcome/email.hjson")
	require.NoError(t, err)
	require.NoError(t, test.Domain.ServerEmail().Add(os.DirFS(templates+"email-user-welcome"), definition))

	definition, err = os.ReadFile(templates + "registration-simple/registration.hjson")
	require.NoError(t, err)
	require.NoError(t, test.Domain.Registration().Add("register-simple", os.DirFS(templates+"registration-simple"), definition))

	// Turn sign-up on
	session, cancel, err := test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	writable := model.NewWritableDomain()
	require.NoError(t, test.Domain.Domain().Load(session, &writable))
	writable.RegistrationID = "register-simple"
	require.NoError(t, test.Domain.Domain().Save(session, &writable, "test"))

	// These are the registrations in server.go
	e := echo.New()
	e.HTTPErrorHandler = func(err error, ctx echo.Context) {
		t.Logf("%s %s: %v", ctx.Request().Method, ctx.Request().URL.Path, derp.RootMessage(err))
		e.DefaultHTTPErrorHandler(err, ctx)
	}
	e.GET("/register", WithRegistration(test.Server, GetRegister))
	e.POST("/register", WithRegistration(test.Server, PostRegister))
	e.POST("/register/complete", AfterRegistrationCommit(WithRegistration(test.Server, PostCompleteRegistration)))

	return signupRoutes{echo: e, test: test, mail: mail}
}

// post sends a urlencoded form to the real routes.  The sign-up form posts with htmx, so a browser marks
// it as a partial request, and the confirmation step is a plain form post.
func (routes signupRoutes) post(path string, form url.Values, htmx bool) *httptest.ResponseRecorder {
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	request.Host = routes.test.Hostname
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if htmx {
		request.Header.Set("HX-Request", "true")
	}
	recorder := httptest.NewRecorder()
	routes.echo.ServeHTTP(recorder, request)
	return recorder
}

// register submits the sign-up form with the given return path, and returns the token from the welcome email
func (routes signupRoutes) register(t *testing.T, username string, next string) string {

	t.Helper()

	response := routes.post("/register", url.Values{
		"displayName":  {"New Member"},
		"emailAddress": {username + "@example.invalid"},
		"username":     {username},
		"next":         {next},
	}, true)
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())

	return routes.mail.confirmationToken(t)
}

// confirm chooses a password for the account behind the token
func (routes signupRoutes) confirm(token string) *httptest.ResponseRecorder {
	const password = "a long enough password, 42!"
	return routes.post("/register/complete", url.Values{"token": {token}, "password": {password}, "password2": {password}}, false)
}

// Someone who starts sign-up from the OAuth consent screen is sent back to /oauth/authorize, with every
// parameter, once they confirm the account and sign in.  Taking either of the two calls that carry the return
// path out of the handlers turns this into a plain /signin redirect.
func TestSignupRoutesReturnToAuthorize(t *testing.T) {

	routes := newSignupRoutes(t)

	token := routes.register(t, "returning", authorizePath)

	// The sealed token carries the path, so it cannot be edited in the email
	opened, err := model.OpenRegistrationConfirmation(token, routes.test.Domain.MasterKey(), routes.test.Domain.Config().DomainID, time.Now())
	require.NoError(t, err)
	require.Equal(t, authorizePath, opened.Next, "PostRegister must keep the return path in the confirmation token")

	response := routes.confirm(token)
	require.Equal(t, http.StatusSeeOther, response.Code, response.Body.String())

	location, err := url.Parse(response.Header().Get("Location"))
	require.NoError(t, err)
	require.Equal(t, "/signin", location.Path)
	require.Equal(t, authorizePath, location.Query().Get("next"), "PostCompleteRegistration must hand the return path on")
	require.Equal(t, authorizePath, calcNextURL(location.Query().Get("next")), "sign-in must send the member on with every parameter")
}

// A return path that is not a plain same-site path is dropped when the form is read, and the member lands on
// the ordinary sign-in page
func TestSignupRoutesDropAHostileReturnPath(t *testing.T) {

	routes := newSignupRoutes(t)

	for index, next := range []string{"//evil.example/x", "https://evil.example/", "/\\evil.example", "javascript:alert(1)", "/signin?next=/x"} {

		token := routes.register(t, "hostile"+strconv.Itoa(index), next)
		response := routes.confirm(token)

		require.Equal(t, http.StatusSeeOther, response.Code, next)
		require.Equal(t, "/signin", response.Header().Get("Location"), "next=%q", next)
	}
}

// Without a return path, sign-up still ends at the sign-in page
func TestSignupRoutesWithoutReturnPath(t *testing.T) {

	routes := newSignupRoutes(t)

	response := routes.confirm(routes.register(t, "plainsignup", ""))

	require.Equal(t, http.StatusSeeOther, response.Code)
	require.Equal(t, "/signin", response.Header().Get("Location"))
}

// When sign-up is turned off, the confirmation answers 404 and never redirects, return path or not
func TestSignupRoutesClosedRegistrationDoesNotRedirect(t *testing.T) {

	routes := newSignupRoutes(t)
	token := routes.register(t, "toolate", authorizePath)

	session, cancel, err := routes.test.Domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	writable := model.NewWritableDomain()
	require.NoError(t, routes.test.Domain.Domain().Load(session, &writable))
	writable.RegistrationID = ""
	require.NoError(t, routes.test.Domain.Domain().Save(session, &writable, "test"))

	response := routes.confirm(token)

	require.Equal(t, http.StatusNotFound, response.Code)
	require.Empty(t, response.Header().Get("Location"))
}

// authenticatedRegisterContext builds a GET /register context for a signed-in member
func authenticatedRegisterContext(t *testing.T, target string) (*steranko.Context, *httptest.ResponseRecorder) {

	t.Helper()

	authorization := model.NewAuthorization()
	authorization.UserID = model.NewUser().UserID
	authorization.Revalidate = time.Now().Unix()

	keys := steranko.New(indieAuthSessionUsers{}, indieAuthSessionKeys{})
	token, err := keys.CreateJWT(&authorization)
	require.NoError(t, err)

	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()

	return keys.Context(echo.New().NewContext(request, recorder)), recorder
}

// A visitor who is already signed in is sent to the return path only when it is a plain same-site path.
// This is the one redirect that reads `next` from a query string, so it must not send anyone off-site.
func TestGetRegisterSignedInRedirect(t *testing.T) {

	for _, tc := range []struct{ name, next, want string }{
		{"authorize path", authorizePath, authorizePath},
		{"no return path", "", "/@me"},
		{"protocol relative", "//evil.example", "/@me"},
		{"backslash", "/\\evil.example", "/@me"},
		{"other site", "https://evil.example/", "/@me"},
		{"script", "javascript:alert(1)", "/@me"},
		{"sign in loop", "/signin", "/@me"},
	} {
		t.Run(tc.name, func(t *testing.T) {

			target := "/register"
			if tc.next != "" {
				target += "?next=" + url.QueryEscape(tc.next)
			}

			ctx, recorder := authenticatedRegisterContext(t, target)

			// A signed-in visitor never reaches the form, so none of the services are used
			require.NoError(t, GetRegister(ctx, nil, nil, nil, nil))
			require.Equal(t, http.StatusFound, recorder.Code)
			require.Equal(t, tc.want, recorder.Header().Get("Location"))
		})
	}
}
