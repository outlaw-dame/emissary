package handler

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"github.com/labstack/echo/v4"
)

// GetCheckout initiates a checkout session with the provided MerchantAccount and Product.
func GetCheckout(ctx *steranko.Context, factory *service.Factory, session data.Session, merchantAccount *model.MerchantAccount, product *model.Product) error {

	const location = "handler.GetCheckout"

	// RULE: The return address comes from the request, and Stripe sends the buyer there when they
	// cancel.  Reduce it to a path on this website first, so a crafted link cannot use the checkout
	// page to send anyone to another website.
	returnURL := checkoutReturnURL(factory.Host(), ctx.QueryParam("return"))

	// RULE: If the buyer is already signed in, then lock the checkout email to the address their
	// session already holds.  This keeps a signed-in buyer from purchasing under (and being redirected
	// toward) a different email.  Anonymous buyers pass an empty value and enter their own at Stripe.
	customerEmail := checkoutEmailAddress(factory, session, getAuthorization(ctx))

	// Create a "checkout" session, and generate a URL where the user will checkout
	merchantAccountService := factory.MerchantAccount()
	checkoutURL, err := merchantAccountService.GetCheckoutURL(merchantAccount, product, returnURL, customerEmail)

	if err != nil {
		return derp.Wrap(err, location, "Retrieving checkout URL")
	}

	// Forward the client to the checkout URL
	return ctx.Redirect(http.StatusTemporaryRedirect, checkoutURL)
}

// GetCheckoutResponse collects the confirmation data from a successful checkout, attaches the
// purchased Privilege to the buyer's email Identity, and grants a guest session ONLY when the buyer
// has already proven ownership of that email.
func GetCheckoutResponse(ctx *steranko.Context, factory *service.Factory, session data.Session, merchantAccount *model.MerchantAccount, product *model.Product) error {

	const location = "handler.GetCheckoutResponse"

	// Verify the Checkout Session and attach the Privilege to the email Identity
	merchantAccountService := factory.MerchantAccount()
	privilege, err := merchantAccountService.ParseCheckoutResponse(session, merchantAccount, product, ctx.QueryParam("transactionId"), ctx.QueryParams())

	if err != nil {
		return derp.Wrap(err, location, "Retrieving checkout URL")
	}

	// The page the buyer came from, now unlocked, or their guest profile when there is none, marked so its
	// template may welcome them.  Only this success path carries the mark: GetCheckout's return address is
	// also Stripe's cancel_url, so a cancelled checkout never does.
	next := checkoutCompleteURL(checkoutNextURL(ctx.QueryParam("return")))
	authorization := getAuthorization(ctx)

	// RULE: If the buyer is already signed in as this Identity, then they have already proven that
	// they own its email. Send them back to the page they bought access to.
	if !privilege.IdentityID.IsZero() && (authorization.IdentityID == privilege.IdentityID) {
		return ctx.Redirect(http.StatusSeeOther, next)
	}

	// RULE: A signed-in User with no Identity yet gets the Identity of their own email address, the
	// same one their session would have been given at sign-in (Identity.LoadForUser) had it
	// existed then.  This trusts the User's email exactly as far as signing in already does, and no
	// further, so their access works now instead of at the session's next revalidation.
	if userOwnsPrivilege(factory, session, authorization, &privilege) {

		authorization.IdentityID = privilege.IdentityID

		if err := factory.Steranko(session).SetCookie(ctx, authorization); err != nil {
			return derp.Wrap(err, location, "Setting authorization cookie")
		}

		return ctx.Redirect(http.StatusSeeOther, next)
	}

	// RULE: Otherwise, the buyer has NOT proven that they own the email that Stripe reported. Stripe
	// does not verify customer emails, so authenticating the buyer as a pre-existing Identity from
	// that email would be an account takeover. Require the standard guest-code (OTP) flow instead:
	// send a one-time signin link to the email on the Privilege, which the buyer must click to claim
	// the purchase and sign in. Do NOT set a session cookie here.  The link returns them to the page
	// they bought access to.
	if err := sendCheckoutClaimCode(ctx, factory, session, &privilege, next); err != nil {
		return derp.Wrap(err, location, "Sending guest code to claim purchase")
	}

	// Tell the buyer to check their inbox to claim the purchase.
	return executeDomainTemplate(ctx, factory, session, "checkout-claim")
}

// sendCheckoutClaimCode emails the buyer the link that claims their purchase.
//
// RULE: This runs on a GET that Stripe's redirect lands on, and anyone can load that return link again and
// again.  Past the guest code limits the buyer still sees the same page, since the codes already sent are in
// their inbox, but no more are sent.
func sendCheckoutClaimCode(ctx echo.Context, factory *service.Factory, session data.Session, privilege *model.Privilege, next string) error {

	if allowed, _ := allowGuestCode(ctx, factory, privilege.IdentifierValue); !allowed {
		return nil
	}

	return factory.Identity().SendGuestCode(session, nil, privilege.IdentifierType, privilege.IdentifierValue, next)
}

// checkoutNextURL returns where a buyer goes after a purchase: the same-origin page they came from,
// or their guest profile, which lists their purchases, when there is none.
func checkoutNextURL(returnURL string) string {

	if returnURL == "" {
		return "/@guest"
	}

	return calcNextURL(returnURL)
}

// checkoutReturnURL returns the address GetCheckout gives Stripe as its return and cancel_url: the page the
// buyer came from, as a path on this website.  It never carries checkout=complete, because a buyer who
// cancels arrives there too.
func checkoutReturnURL(host string, returnURL string) string {
	return host + calcNextURL(returnURL)
}

// checkoutCompleteURL adds checkout=complete to the query of a same-origin path, keeping the rest of its query
// and its fragment, so the page a buyer lands on after paying may show a welcome.  It is a display hint
// only: anyone can type it, so nothing may ever be granted or unlocked because it is present.  A value that
// does not parse as a same-origin path is returned unchanged.
func checkoutCompleteURL(next string) string {

	parsed, err := url.Parse(next)

	if (err != nil) || (parsed.Scheme != "") || (parsed.Host != "") || !strings.HasPrefix(parsed.Path, "/") || strings.HasPrefix(parsed.Path, "//") {
		return next
	}

	query := parsed.Query()
	query.Set("checkout", "complete")
	parsed.RawQuery = query.Encode()

	return parsed.String()
}

// checkoutEmailAddress returns the email address that a signed-in buyer must check out with: their
// Identity's, or else their User's.  It returns "" for an anonymous buyer, or when neither is known.
func checkoutEmailAddress(factory *service.Factory, session data.Session, authorization model.Authorization) string {

	if !authorization.IdentityID.IsZero() {
		identity := model.NewIdentity()
		if err := factory.Identity().LoadByID(session, authorization.IdentityID, &identity); err == nil {
			return identity.EmailAddress
		}
		return ""
	}

	if authorization.IsAuthenticated() {
		user := model.NewUser()
		if err := factory.User().LoadByID(session, authorization.UserID, &user); err == nil {
			return user.EmailAddress
		}
	}

	return ""
}

// userOwnsPrivilege returns TRUE when a signed-in User whose session holds no Identity bought this
// Privilege under their own email address: the Identity that sign-in would give their session
// (Identity.LoadForUser) is the Identity that holds the Privilege.
func userOwnsPrivilege(factory *service.Factory, session data.Session, authorization model.Authorization, privilege *model.Privilege) bool {

	if !authorization.IsAuthenticated() || !authorization.IdentityID.IsZero() {
		return false
	}

	if privilege.IdentityID.IsZero() || (privilege.IdentifierType != model.IdentifierTypeEmail) {
		return false
	}

	user := model.NewUser()
	if err := factory.User().LoadByID(session, authorization.UserID, &user); err != nil {
		return false
	}

	identity := model.NewIdentity()
	if err := factory.Identity().LoadForUser(session, &user, &identity); err != nil {
		return false
	}

	return identity.IdentityID == privilege.IdentityID
}
