package handler

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/remote"
	"github.com/benpate/remote/options"
	"github.com/benpate/steranko"
	"github.com/stripe/stripe-go/v78"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// stripeAPI is where Stripe's REST API lives. Tests point it at a fake server, which is also the only
// reason allowPrivateIPs exists. Production never changes either value.
var stripeAPI = struct {
	base            string
	allowPrivateIPs bool
}{base: "https://api.stripe.com"}

// GetStripeConnect shows a page that asks the signed-in User to confirm they want to link a Stripe
// account. It changes nothing and calls nobody: a GET can be fired by a prefetcher, a crawler, or an
// image tag on another site, so the account is only created by PostStripeConnect.
func GetStripeConnect(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {
	return executeDomainTemplate(ctx, factory, session, "stripe-connect-confirm")
}

// PostStripeConnect links the signed-in User to Stripe Connect. It finds or creates their one
// MerchantAccount for the Connection's mode, makes sure that account has a Stripe account behind it,
// and sends them to Stripe's onboarding page. Repeating it (double click, retry, two servers) lands on
// the same MerchantAccount and the same Stripe account, because the database arbitrates the first and
// Stripe's idempotency key arbitrates the second.
func PostStripeConnect(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.PostStripeConnect"

	merchantAccountService := factory.MerchantAccount()

	// A refresh link from Stripe names the account it belongs to. That account must be the signed-in
	// User's own: a missing, malformed, or someone else's ID is "not found", never an account link.
	requestedID := ctx.FormValue("merchantAccountId")
	merchantAccount := model.NewMerchantAccount()

	if requestedID != "" {

		merchantAccountID, err := primitive.ObjectIDFromHex(requestedID)

		if err != nil {
			return derp.NotFound(location, "MerchantAccount not found")
		}

		if err := merchantAccountService.LoadByUserAndID(session, user.UserID, merchantAccountID, &merchantAccount); err != nil {
			if derp.IsNotFound(err) {
				return derp.NotFound(location, "MerchantAccount not found")
			}
			return derp.Wrap(err, location, "Loading MerchantAccount")
		}

		if merchantAccount.Type != model.ConnectionProviderStripeConnect {
			return derp.NotFound(location, "MerchantAccount not found")
		}
	}

	// Load the Connection from the database
	connectionService := factory.Connection()
	connection := model.NewConnection()

	if err := connectionService.LoadByProvider(session, model.ConnectionProviderStripeConnect, &connection); err != nil {
		return derp.Wrap(err, location, "Loading Stripe-Connect Connection")
	}

	vault, err := connectionService.DecryptVault(&connection)

	if err != nil {
		return derp.Wrap(err, location, "Decrypting Vault data")
	}

	restrictedKey := vault.GetString("restrictedKey")

	// Without a refresh link, find or create this User's account for the Connection's mode
	if requestedID == "" {

		merchantAccount.UserID = user.UserID
		merchantAccount.Type = model.ConnectionProviderStripeConnect
		merchantAccount.LiveMode = connection.Data.GetString("liveMode") == "LIVE"
		merchantAccount.Name = "Stripe Connect"
		merchantAccount.Vault.SetString("restrictedKey", restrictedKey)

		if err := merchantAccountService.LoadOrCreate(session, &merchantAccount, "Linked by User"); err != nil {
			return derp.Wrap(err, location, "Creating MerchantAccount", derp.WithInternalError())
		}
	}

	// Create the ACCOUNT on Stripe, unless an earlier attempt already did. The MerchantAccount's ID is
	// the idempotency key, so even a retry that lost the saved ID gets the same Stripe account back.
	stripeAccountID := merchantAccount.Plaintext.GetString("accountId")

	if stripeAccountID == "" {

		stripeAccount := stripe.Account{}

		accountTransaction := remote.Post(stripeAPI.base+"/v1/accounts").
			Header("Idempotency-Key", "emissary-connect-"+merchantAccount.MerchantAccountID.Hex()).
			Form("controller[fees][payer]", "account").           // Merchant is responsible for fees
			Form("controller[losses][payments]", "stripe").       // Stripe is responsible for losses from this Merchant
			Form("controller[requirement_collection]", "stripe"). // Stripe is responsible for collecting requirements
			AllowPrivateIPs(stripeAPI.allowPrivateIPs).
			With(options.BasicAuth(restrictedKey, "")).
			Result(&stripeAccount)

		if err := accountTransaction.Send(); err != nil {
			return derp.Wrap(err, location, "Creating account on Stripe", derp.WithInternalError())
		}

		if stripeAccount.ID == "" {
			return derp.Internal(location, "Stripe did not return an account ID")
		}

		// Remember the Stripe account (including its ID) on the MerchantAccount
		stripeAccountID = stripeAccount.ID
		merchantAccount.Plaintext.SetString("accountId", stripeAccountID)

		if err := merchantAccountService.Save(session, &merchantAccount, "Linked by User"); err != nil {
			return derp.Wrap(err, location, "Saving MerchantAccount", derp.WithInternalError())
		}
	}

	// Create a new ACCOUNT LINK on Stripe. These are single-use and short-lived, so a new one is
	// made every time.
	accountLink := stripe.AccountLink{}
	returnURL := factory.Host() + "/@me/settings/payments"
	refreshURL := factory.Host() + "/.stripe-connect/connect?merchantAccountId=" + merchantAccount.MerchantAccountID.Hex()

	accountLinkTransaction := remote.Post(stripeAPI.base+"/v1/account_links").
		Form("account", stripeAccountID).
		Form("refresh_url", refreshURL).
		Form("return_url", returnURL).
		Form("type", "account_onboarding").
		AllowPrivateIPs(stripeAPI.allowPrivateIPs).
		With(options.BasicAuth(restrictedKey, "")).
		Result(&accountLink)

	if err := accountLinkTransaction.Send(); err != nil {
		return derp.Wrap(err, location, "Creating account link on Stripe", derp.WithInternalError())
	}

	// Only send the browser to a Stripe page that Stripe's own host serves
	if !isStripeURL(accountLink.URL) {
		return derp.Internal(location, "Stripe returned an unexpected account link")
	}

	return ctx.Redirect(http.StatusSeeOther, accountLink.URL)
}

// isStripeURL returns TRUE for an https URL on stripe.com or one of its subdomains
func isStripeURL(value string) bool {

	parsed, err := url.Parse(value)

	if err != nil || parsed.Scheme != "https" {
		return false
	}

	host := strings.ToLower(parsed.Hostname())
	return host == "stripe.com" || strings.HasSuffix(host, ".stripe.com")
}

// PostStripeConnectWebhook_Checkout processes inbound webhook events for a specific MerchantAccount
func PostStripeConnectWebhook_Checkout(ctx *steranko.Context, factory *service.Factory, session data.Session, connection *model.Connection) error {

	const location = "handler.PostStripeConnectWebhook_Checkout"

	// RULE: Connection must be a STRIPE CONNECT account
	if connection.ProviderID != model.ConnectionProviderStripeConnect {
		return derp.NotImplemented(location, "This Webhook handler is only valid for Stripe Connect accounts")
	}

	// Retrieve the webhook signing key from the Vault
	vault, err := factory.Connection().DecryptVault(connection, "webhookSecret")

	if err != nil {
		return derp.Wrap(err, location, "Decrypting webhook secret")
	}

	liveMode := connection.Data.GetString("liveMode") == "LIVE"

	// Process the Stripe WebHook data
	if err = stripe_ProcessWebhook(factory, session, ctx.Request(), vault.GetString("webhookSecret"), liveMode); err != nil {

		// Suppress errors from subscriptions that are not found on this server
		if derp.IsNotFound(err) {
			return nil
		}

		// All other errors are reported to the caller
		return derp.Wrap(err, location, "Processing webhook data")
	}

	// Success. WebHook complete.
	return ctx.NoContent(http.StatusOK)
}
