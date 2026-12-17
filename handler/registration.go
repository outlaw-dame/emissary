package handler

import (
	"html/template"
	"mime"
	"net/http"
	"time"

	"github.com/EmissarySocial/emissary/build"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/honeypot"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"github.com/labstack/echo/v4"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetRegister generates an echo.HandlerFunc that handles GET /register requests
func GetRegister(ctx *steranko.Context, factory *service.Factory, session data.Session, readOnlyDomain *model.Domain, registration *model.Registration) error {

	const location = "handler.GetRegister"

	// If the user is already signed in, then send them back to where they came from (for example,
	// an OAuth consent screen), or to their home page.
	if authorization := getAuthorization(ctx); authorization.IsAuthenticated() {
		if next := registrationReturnPath(ctx.QueryParam("next")); next != "" {
			return ctx.Redirect(http.StatusFound, next)
		}
		return ctx.Redirect(http.StatusFound, "/@me")
	}

	// Build the registration form
	actionID := getActionID(ctx)

	b, err := build.NewRegistration(factory, session, ctx.Request(), ctx.Response(), registration, actionID)

	if err != nil {
		return derp.Wrap(err, location, "Creating Builder")
	}

	// Return a response to the client
	if err := build.AsHTML(ctx, factory, b, build.ActionMethodGet); err != nil {
		return derp.Wrap(err, location, "Building HTML")
	}

	return nil
}

// PostRegister accepts a registration form, and begins the sign-up process for a new User
func PostRegister(ctx *steranko.Context, factory *service.Factory, session data.Session, readOnlyDomain *model.Domain, registration *model.Registration) error {

	const location = "handler.PostPreRegister"

	// Prevent obviously malicious requests
	if err := honeypot.Validate(ctx.Request(), "firstName", "lastName", "fullName", "phoneNumber", "address1", "address2", "city", "state", "postalCode", "country"); err != nil {
		derp.Report(err)

		return inlineError(ctx, "Username taken.  Please choose again.")
	}

	txn, err := bindRegistrationTxn(ctx)

	if err != nil {
		return derp.Wrap(err, location, "Binding user input")
	}

	// Validate the transaction
	if err := factory.Registration().Validate(session, factory.User(), readOnlyDomain, txn); err != nil {
		derp.Report(derp.Wrap(err, location, "Validating registration"))
		return inlineError(ctx, derp.RootMessage(err))
	}

	// Never transport a password through an emailed link. Set it only after explicit confirmation.
	txn.Password = ""

	// Send Welcome Email that includes the user's registration token
	if err := factory.Email().SendWelcome(session, txn); err != nil {
		return derp.Wrap(err, location, "Sending welcome email")
	}

	// Build confirmation response
	b, err := build.NewRegistration(factory, session, ctx.Request(), ctx.Response(), registration, "confirm")

	if err != nil {
		return derp.Wrap(err, location, "Creating Builder")
	}

	if err := build.AsHTML(ctx, factory, b, build.ActionMethodGet); err != nil {
		return derp.Wrap(err, location, "Building HTML")
	}

	// Report success to the client
	return nil
}

// bindRegistrationTxn collects the sign-up form into a transaction.  Only the form fields are taken from
// the request.  The identity is always made here, and the return path is kept only if it is a safe local
// path, so it can travel inside the sealed confirmation token without the emailed link being editable.
func bindRegistrationTxn(ctx echo.Context) (model.RegistrationTxn, error) {

	const location = "handler.bindRegistrationTxn"

	txn := model.NewRegistrationTxn()

	if err := ctx.Bind(&txn); err != nil {
		return model.RegistrationTxn{}, derp.Wrap(err, location, "Binding user input")
	}

	// JSON binding can populate fields that are not present in a browser form.
	// Always replace the transaction identity with a server-generated value.
	txn.UserID = primitive.NewObjectID().Hex()

	// Remember where the new member was headed (for example, an OAuth consent screen)
	txn.Next = registrationReturnPath(ctx.Request().PostFormValue("next"))

	return txn, nil
}

// rememberRegistrationNext hands the return path from the confirmation step to AfterRegistrationCommit.
// It is checked again there, right before it is used.
func rememberRegistrationNext(ctx echo.Context, txn model.RegistrationTxn) {
	ctx.Set(registrationNextKey, txn.Next)
}

// The confirmation page contains no scripts, external resources or automatic
// submission. Mail scanners and link previews may read it without creating an account.
var registrationConfirmationPage = template.Must(template.New("registration-confirmation").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>Confirm your account</title></head>
<body><main><h1>Confirm your account</h1><p>Choose a password to finish creating your account.</p>
<form method="post" action="/register/complete">
<input type="hidden" name="token" value="{{.}}">
<p><label for="password">Password</label><input id="password" name="password" type="password" autocomplete="new-password" minlength="8" required></p>
<p><label for="password2">Confirm password</label><input id="password2" name="password2" type="password" autocomplete="new-password" minlength="8" required></p>
<button type="submit">Create account</button>
</form></main></body></html>`))

func registrationConfirmationHeaders(ctx *steranko.Context) {
	ctx.Response().Header().Set("Cache-Control", "no-store")
	ctx.Response().Header().Set("Referrer-Policy", "no-referrer")
	ctx.Response().Header().Set("Content-Security-Policy", "default-src 'none'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'")
}

// GetCompleteRegistration validates the link and renders a read-only confirmation.
// HEAD and GET never redeem the token, create an account, or establish a session.
func GetCompleteRegistration(ctx *steranko.Context, factory *service.Factory, session data.Session, readOnlyDomain *model.Domain, registration *model.Registration) error {
	registrationConfirmationHeaders(ctx)
	token := ctx.QueryParam("token")
	if _, err := model.OpenRegistrationConfirmation(token, factory.MasterKey(), factory.Config().DomainID, time.Now()); err != nil {
		return derp.BadRequest("handler.GetCompleteRegistration", "Invalid or expired registration confirmation. Please register again.")
	}
	if ctx.Request().Method == http.MethodHead {
		return ctx.NoContent(http.StatusOK)
	}
	ctx.Response().Header().Set("Content-Type", "text/html; charset=utf-8")
	return registrationConfirmationPage.Execute(ctx.Response(), token)
}

// Confirmation credentials must come from a bounded, unambiguous POST body.
const maxRegistrationConfirmationFormBytes = 64 * 1024

func parseRegistrationConfirmationForm(w http.ResponseWriter, r *http.Request) (token, password, confirmation string, err error) {
	const location = "handler.parseRegistrationConfirmationForm"
	mediaType, _, mediaErr := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if r.Method != http.MethodPost || r.URL.RawQuery != "" || mediaErr != nil || mediaType != "application/x-www-form-urlencoded" {
		return "", "", "", derp.BadRequest(location, "Invalid registration confirmation form.")
	}
	if r.ContentLength > maxRegistrationConfirmationFormBytes {
		return "", "", "", derp.BadRequest(location, "Invalid registration confirmation form.")
	}
	// ParseForm caches a successful parse, so a transaction retry can reuse it.
	r.Body = http.MaxBytesReader(w, r.Body, maxRegistrationConfirmationFormBytes)
	if err := r.ParseForm(); err != nil {
		return "", "", "", derp.BadRequest(location, "Invalid registration confirmation form.")
	}
	// Do not use FormValue: it ignores parse failures and accepts query values.
	form := r.PostForm
	if len(form) != 3 || len(form["token"]) != 1 || len(form["password"]) != 1 || len(form["password2"]) != 1 {
		return "", "", "", derp.BadRequest(location, "Invalid registration confirmation form.")
	}
	token, password, confirmation = form.Get("token"), form.Get("password"), form.Get("password2")
	if token == "" || password == "" || confirmation == "" || len(token)+len(password)+len(confirmation) > maxRegistrationConfirmationFormBytes {
		return "", "", "", derp.BadRequest(location, "Invalid registration confirmation form.")
	}
	return token, password, confirmation, nil
}

// PostCompleteRegistration runs inside the existing WithRegistration write
// transaction. The durable redemption receipt and account creation commit together.
func PostCompleteRegistration(ctx *steranko.Context, factory *service.Factory, session data.Session, readOnlyDomain *model.Domain, registration *model.Registration) error {
	const location = "handler.PostCompleteRegistration"
	registrationConfirmationHeaders(ctx)
	if getAuthorization(ctx).IsAuthenticated() {
		return derp.Forbidden(location, "Sign out before confirming a new account.")
	}
	token, password, confirmation, err := parseRegistrationConfirmationForm(ctx.Response(), ctx.Request())
	if err != nil {
		return err
	}
	txn, err := model.OpenRegistrationConfirmation(token, factory.MasterKey(), factory.Config().DomainID, time.Now())
	if err != nil {
		return derp.BadRequest(location, "Invalid or expired registration confirmation. Please register again.")
	}
	if password != confirmation {
		return derp.BadRequest(location, "Passwords do not match.")
	}
	if err := factory.Steranko(session).ValidatePassword(password); err != nil {
		return derp.BadRequest(location, "Password does not meet requirements.")
	}
	txn.Password = password
	txn.AcceptLanguage = ctx.Request().Header.Get("Accept-Language")
	if err := factory.Registration().Validate(session, factory.User(), readOnlyDomain, txn); err != nil {
		return derp.Wrap(err, location, "Validating registration")
	}
	id, err := primitive.ObjectIDFromHex(txn.UserID)
	if err != nil || id.IsZero() {
		return derp.BadRequest(location, "Invalid registration confirmation.")
	}
	if err := queries.ClaimRegistrationConfirmation(session, id, time.Now()); err != nil {
		return err
	}
	if _, err := factory.Registration().Register(session, factory.Group(), factory.User(), factory.Steranko(session), readOnlyDomain, txn); err != nil {
		// Return the failure to abort the transaction, including the receipt.
		return derp.Wrap(err, location, "Creating account")
	}
	// Do not issue an authenticated cookie before the transaction commits.
	// The next request must authenticate through the ordinary sign-in path.
	rememberRegistrationNext(ctx, txn)
	return nil
}

// registrationNextKey carries the validated return path from PostCompleteRegistration to AfterRegistrationCommit
const registrationNextKey = "registrationNext"

// AfterRegistrationCommit writes success only after the transaction wrapper
// returned successfully. A closed registration form may already have sent 404.
func AfterRegistrationCommit(next echo.HandlerFunc) echo.HandlerFunc {
	return func(ctx echo.Context) error {
		if err := next(ctx); err != nil {
			return err
		}
		if ctx.Response().Committed {
			return nil
		}
		if next, ok := ctx.Get(registrationNextKey).(string); ok && registrationReturnPath(next) != "" {
			return ctx.Redirect(http.StatusSeeOther, signInAndReturnTo(next))
		}
		return ctx.Redirect(http.StatusSeeOther, "/signin")
	}
}

// PostUpdateRegistration generates an echo.HandlerFunc that handles POST /register requests
func PostUpdateRegistration(ctx *steranko.Context, factory *service.Factory, session data.Session, readOnlyDomain *model.Domain, registration *model.Registration) error {

	const location = "handler.PostRegister"

	// Collect User info
	userInfo := struct {
		Source   string `json:"source"`
		SourceID string `json:"sourceId"`
	}{}

	if err := ctx.Bind(&userInfo); err != nil {
		return derp.Wrap(err, location, "Binding user input")
	}

	// Collect transaction info
	txn := model.NewRegistrationTxn()

	if err := ctx.Bind(&txn); err != nil {
		return derp.Wrap(err, location, "Binding user input")
	}

	// Validate the Transaction
	secret := readOnlyDomain.RegistrationData.GetString("secret")

	if secret == "" {
		return derp.NotFound(location, "Secret not found")
	}

	if !txn.IsValid(secret) {
		return derp.BadRequest(location, "Invalid Registration Transaction")
	}

	// Update the User' registration
	registrationService := factory.Registration()

	if err := registrationService.UpdateRegistration(session, factory.Group(), factory.User(), factory.Steranko(session), readOnlyDomain, userInfo.Source, userInfo.SourceID, txn); err != nil {
		return derp.Wrap(err, location, "Updating user registration")
	}

	return ctx.NoContent(200)
}
