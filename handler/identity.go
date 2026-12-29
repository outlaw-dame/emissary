package handler

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/build"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/html"
	"github.com/benpate/rosetta/convert"
	"github.com/benpate/steranko"
	"github.com/golang-jwt/jwt/v5"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetIdentity handles GET request for the /@guest route
func GetIdentity(ctx *steranko.Context, factory *service.Factory, session data.Session, identity *model.Identity) error {
	return buildIdentity(ctx, factory, session, identity, build.ActionMethodGet)
}

// PostIdentity handles POST request for the /@guest route
func PostIdentity(ctx *steranko.Context, factory *service.Factory, session data.Session, identity *model.Identity) error {
	return buildIdentity(ctx, factory, session, identity, build.ActionMethodPost)
}

// buildIdentity is the common function that handles both GET and POSt requests for the /@guest route.
func buildIdentity(ctx *steranko.Context, factory *service.Factory, session data.Session, identity *model.Identity, actionMethod build.ActionMethod) error {
	const location = "handler.GetIdentity"

	// Create a builder
	actionID := getActionID(ctx)
	builder, err := build.NewIdentity(factory, session, ctx.Request(), ctx.Response(), identity, actionID)

	if err != nil {
		return derp.Wrap(err, location, "Creating builder")
	}

	// Build the HTML response
	if err := build.AsHTML(ctx, factory, builder, actionMethod); err != nil {
		return derp.Wrap(err, location, "Building page")
	}

	return ctx.NoContent(http.StatusOK)
}

// GetPrivilegeDelete renders the confirmation prompt for canceling a guest Privilege
func GetPrivilegeDelete(ctx *steranko.Context, factory *service.Factory, session data.Session, identity *model.Identity, privilege *model.Privilege) error {

	if privilege.IsRecurring() {
		b := html.New()
		b.H1()
		b.I().Class("bi bi-exclamation-triangle-fill margin-right-sm").Close()
		b.Span().InnerText("Confirm Cancelation").Close()
		b.Close()

		b.Div().InnerText("If you cancel this subscription, it will take effect immediately and you will lose access to any content you have purchased.  There is NO UNDO.").Close()

		b.Div().Class("margin-top-lg")
		b.Button().Class("warning").Data("hx-post", ctx.Request().URL.String())
		b.Span().Class("htmx-request-hide").InnerText("Cancel Subscription Now").Close()
		b.Span().Class("htmx-request-show")
		b.I().Class("spin bi bi-arrow-clockwise").Close()
		b.Span().InnerText("Canceling...").Close()
		b.Close()
		b.Close()
		b.Button().Script("on click trigger closeModal").InnerText("Keep Subscription").Close()
		b.CloseAll()

		result := build.WrapModal(ctx.Response().Writer, b.String())
		return ctx.HTML(http.StatusOK, result)
	}

	user := model.NewUser()
	if err := factory.User().LoadByID(session, privilege.UserID, &user); err != nil {
		return derp.Wrap(err, "handler.GetPrivilegeDelete", "Loading User for Privilege", privilege.PrivilegeID)
	}

	b := html.New()
	b.H1().InnerText("How to Request a Refund:").Close()
	b.Div()
	b.Span().InnerText("Automatic refunds are not available for digital goods. To request a refund, please email ").Close()
	b.A("mailto:" + user.EmailAddress).InnerText(user.EmailAddress).Close()
	b.Span().InnerText(" directly.").Close()
	b.Close()

	b.Div().Class("margin-top-lg")
	b.Button().Script("on click trigger closeModal").InnerText("Close Window").Close()
	b.CloseAll()

	result := build.WrapModal(ctx.Response().Writer, b.String())
	return ctx.HTML(http.StatusOK, result)

}

// PostPrivilegeDelete cancels a guest Privilege, ending any recurring subscription behind it
func PostPrivilegeDelete(ctx *steranko.Context, factory *service.Factory, session data.Session, identity *model.Identity, privilege *model.Privilege) error {

	const location = "handler.PostPrivilegeCancel"

	if !privilege.IsRecurring() {
		return derp.BadRequest(location, "Privilege is not recurring", privilege.PrivilegeID)
	}

	// Cancel the privilege
	if err := factory.Privilege().Cancel(session, privilege); err != nil {
		return derp.Wrap(err, location, "Cancelling privilege", privilege.PrivilegeID)
	}

	// Close the modal and refresh the page
	return closeModalAndRefreshPage(ctx)
}

// GetIdentitySignin displays the Signin page for guest Identities
func GetIdentitySignin(ctx *steranko.Context, factory *service.Factory, session data.Session) error {
	return executeDomainTemplate(ctx, factory, session, "guest-signin")
}

// PostIdentitySignin accepts POST from the guest Signin page, and sends
// guest signin codes to the email/handle provided by the user.
//
// RULE: Every well-formed identifier gets the same answer, whether or not the address has an Identity, the
// actor resolves, or the send fails.  Otherwise this page tells a stranger which addresses (and which
// fediverse accounts) are known here.  Only the format of what was typed, and the limits, change the answer.
func PostIdentitySignin(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	const location = "handler.PostIdentitySignin"

	// Collect parameters from the request
	identityService := factory.Identity()
	identifier := strings.TrimSpace(ctx.FormValue("identifier"))

	identifierType := ""

	if len(identifier) <= guestCodeMaxIdentifier {
		identifierType = identityService.GuessIdentifierType(identifier)
	}

	if identifierType == "" {
		return derp.BadRequest(location, "Unrecognized Identifier Type")
	}

	// Stop a flood before anything is sent
	if allowed, _ := allowGuestCode(ctx, factory, identifier); !allowed {
		return guestCodeRefused(ctx)
	}

	// Create and send a guest signin code.  A failure goes to the log and never to the caller.
	if err := identityService.SendGuestCode(session, nil, identifierType, identifier, ""); err != nil {
		derp.Report(derp.Wrap(err, location, "Sending Guest Code"))
	}

	// Write a response to the caller
	b := html.New()
	b.H1().InnerText("Please check your inbox").Close()
	b.Div().InnerText("If that address can receive a signin code, it should be delivered in just a moment. Please click the link you find there to sign in.").Close()
	ctx.Response().Header().Set("Hx-Retarget", "#response")

	// Done!
	return ctx.HTML(http.StatusOK, b.String())
}

// guestCodeRefused answers a request that went over the guest code limits.  Retry-After is already set.
func guestCodeRefused(ctx *steranko.Context) error {

	header := ctx.Response().Header()
	header.Set("Hx-Reswap", "innerHTML")
	header.Set("Hx-Retarget", "#htmx-response-message")

	return ctx.String(http.StatusTooManyRequests, `<span class="text-red">Too many signin codes have been requested. Please wait a few minutes and try again.</span>`)
}

// GetIdentitySigninWithJWT shows the page behind the link in a guest signin email.  It only checks the code and
// asks the guest to confirm: signing in happens on the POST.  Mail scanners, link previews, and web pages that
// load the link on someone's behalf all use GET, and none of them should sign a browser in or use up the code.
func GetIdentitySigninWithJWT(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	const location = "handler.GetIdentitySigninWithJWT"

	tokenString := ctx.Param("jwt")
	claims, err := factory.Identity().ReadGuestCode(tokenString)

	if err != nil {
		return guestCodeInvalid(ctx, factory, session)
	}

	builder := build.NewGuestSigninConfirm(
		factory,
		session,
		ctx.Request(),
		ctx.Response(),
		build.MaskIdentifier(convert.String(claims["T"]), convert.String(claims["A"])),
		"/@guest/signin/"+url.PathEscape(tokenString),
	)

	// The page is private to whoever holds the link, so nothing should keep a copy of it
	ctx.Response().Header().Set("Cache-Control", "no-store")
	ctx.Response().Header().Set("Referrer-Policy", "no-referrer")

	if err := executeThemeTemplate(ctx, factory, "guest-signin-confirm", builder); err != nil {
		return derp.Wrap(err, location, "Rendering confirm page")
	}

	return nil
}

// guestCodeInvalid answers for any code that cannot be used, whether it was forged, expired, or already
// used.  It is one page on purpose, so the answer says nothing about which.
func guestCodeInvalid(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	ctx.Response().Header().Set("Cache-Control", "no-store")

	builder := build.NewTheme(factory, session, ctx.Request(), ctx.Response())
	return executeThemeTemplateStatus(ctx, factory, "guest-signin-invalid", builder, http.StatusGone)
}

// PostIdentitySigninWithJWT receives the confirmation from the page behind a guest signin link, and signs
// the guest into the website with their Identity.  A code works for one request only: the first POST to use
// it signs in, and every other one, however close behind, is answered as an expired link.
func PostIdentitySigninWithJWT(ctx *steranko.Context, factory *service.Factory, session data.Session) error {

	const location = "handler.PostIdentitySigninWithJWT"

	// Get the Authorization from the Request
	authorization := getAuthorization(ctx)

	// Read the code, then use it up.  The record is written outside this request's transaction, so a
	// rolled-back sign-in cannot quietly give the code back.  A sign-in that fails hands it back on purpose, below.
	tokenString := ctx.Param("jwt")
	identityService := factory.Identity()
	claims, err := identityService.ReadGuestCode(tokenString)

	if err != nil {
		return guestCodeInvalid(ctx, factory, session)
	}

	first, err := identityService.UseGuestCode(ctx.Request().Context(), session, tokenString, claims)

	if err != nil {
		return derp.Wrap(err, location, "Using guest code")
	}

	if !first {
		return guestCodeInvalid(ctx, factory, session)
	}

	// If the sign-in fails before it gives the guest anything, hand the code back so the link still works
	// when they try again. A failed step sets no cookie and its changes roll back with the transaction, so
	// nobody is holding a session from this code, and releasing it opens no replay.
	if err := signInWithGuestCode(ctx, factory, session, authorization, claims); err != nil {

		release, cancel := context.WithTimeout(context.WithoutCancel(ctx.Request().Context()), 10*time.Second)
		defer cancel()

		if releaseErr := identityService.ReleaseGuestCode(release, session, tokenString, claims); releaseErr != nil {
			derp.Report(derp.Wrap(releaseErr, location, "Releasing guest code after a failed sign-in"))
		}

		return err
	}

	return ctx.Redirect(http.StatusSeeOther, guestCodeNextURL(claims))
}

// signInWithGuestCode does the work behind a guest code that has just been used: it loads or creates the
// guest's Identity and signs them in, or adds the identifier to the Identity they already have.
func signInWithGuestCode(ctx *steranko.Context, factory *service.Factory, session data.Session, authorization model.Authorization, claims jwt.MapClaims) error {

	const location = "handler.signInWithGuestCode"

	identityService := factory.Identity()

	// Collect the identifier and identifier type from the JWT claims
	identifier := convert.String(claims["A"])     // nolint:scopeguard
	identifierType := convert.String(claims["T"]) // nolint:scopeguard

	// If the JWT token has an IdentityID, then set this in the Authorization
	// (overriding a pre-existing IdentityID, if any)
	if identityID, exists := claims["I"]; exists {
		identityIDstring := convert.String(identityID)
		if identityID, err := primitive.ObjectIDFromHex(identityIDstring); err == nil {
			authorization.IdentityID = identityID
		}
	}

	switch authorization.IdentityID {

	// If the JWT is not already linked to an Identity, then load or create one from scratch.
	case primitive.NilObjectID:

		identity, err := identityService.LoadOrCreate(session, "", identifierType, identifier)

		if err != nil {
			return derp.Internal(location, "Unable to load/creating new Identity", identifier)
		}

		// Update the Authorization with the (new?) IdentityID.  The guest code proved it, so a
		// signed-in User keeps it across revalidation even when it is not their own email's.
		authorization.IdentityID = identity.IdentityID
		authorization.IdentityProven = true

		// Create a new JWT token and return it as a cookie
		if err := factory.Steranko(session).SetCookie(ctx, authorization); err != nil {
			return derp.Wrap(err, location, "Setting authorization cookie")
		}

	// Otherwise, add/update the identifier in the existing Identity
	default:

		identity := model.NewIdentity()

		if err := identityService.LoadByID(session, authorization.IdentityID, &identity); err != nil {
			return derp.Wrap(err, location, "Loading Identity by ID", authorization.IdentityID)
		}

		identity.SetIdentifier(identifierType, identifier)

		if err := identityService.Save(session, &identity, "Added/Updated Identifier: "+identifierType); err != nil {
			return derp.Wrap(err, location, "Saving Identity with new identifier", identity.IdentityID)
		}
	}

	return nil
}

// guestCodeNextURL returns where a guest goes after signing in with a guest code: the same-origin
// path the code carries (such as the article they bought access to), or their guest profile.
func guestCodeNextURL(claims jwt.MapClaims) string {

	next := convert.String(claims["N"])

	if next == "" {
		return "/@guest"
	}

	return calcNextURL(next)
}

// PostIdentityIdentifier allows guests to edit the identifiers for their Identity.
func PostIdentityIdentifier(ctx *steranko.Context, factory *service.Factory, session data.Session, identity *model.Identity) error {

	const location = "handler.PostIdentityEditIdentifier"

	// Get the identifier type and value from the request
	identifierType := ctx.FormValue("identifierType")
	identifierValue := ctx.FormValue("identifier") // nolint:scopeguard
	identityService := factory.Identity()

	// If we're setting a new identifier, then send a guest code to the user
	if identifierValue != "" {

		if allowed, _ := allowGuestCode(ctx, factory, identifierValue); !allowed {
			return inlineError(ctx, "Too many signin codes have been requested. Please wait a few minutes and try again.")
		}

		if err := identityService.SendGuestCode(session, identity, identifierType, identifierValue, ""); err != nil {
			derp.Report(derp.Wrap(err, location, "Setting identifier on Identity"))
			return inlineError(ctx, "Unable to send signin code.")
		}

		return ctx.Redirect(http.StatusSeeOther, "/@guest/confirm")
	}

	// Fall through means we're deleting an existing identifier
	identity.SetIdentifier(identifierType, "")

	if err := identityService.Save(session, identity, "Removed identifier: "+identifierType); err != nil {
		return derp.Wrap(err, location, "Saving Identity", identity.IdentityID)
	}

	return closeModalAndRefreshPage(ctx)
}
