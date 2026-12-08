package mastodon

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/benpate/data"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/toot/object"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// quoteEntity returns Mastodon's Quote entity (https://docs.joinmastodon.org/entities/Quote/) for a post that
// quotes `quoteURL`, in the consent state Emissary verified (model.QuoteState*), and nil when the post quotes
// nothing, or quotes it only through a property older than FEP-044f, which Mastodon does not show as a quote
// either.  The quoted post is embedded only when its author consented ("accepted"), and as a shallow Status
// whose own quote is left out, as Mastodon's ShallowStatus does; until then a client shows the quote as
// pending, without the quoted post, as FEP-044f asks.  `loadQuoted` loads the quoted post as a Status, and
// returns the state to show instead when it cannot: "deleted" when it is gone, or "unauthorized" when it is
// not public (see quotedStatusLoader).
func quoteEntity(quoteURL string, state string, loadQuoted func(url string) (object.Status, string)) *object.Quote {

	if (quoteURL == "") || (state == "") || (state == model.QuoteStateLegacy) {
		return nil
	}

	if state != model.QuoteStateAccepted {
		return &object.Quote{State: state}
	}

	quoted, loadedState := loadQuoted(quoteURL)

	if loadedState != model.QuoteStateAccepted {
		return &object.Quote{State: loadedState}
	}

	quoted.Quote = nil
	return &object.Quote{State: model.QuoteStateAccepted, QuotedStatus: &quoted}
}

// quoteStateUnauthorized is Mastodon's Quote state for a quoted post the viewer may not see
const quoteStateUnauthorized = "unauthorized"

// quotedStatusLoader returns a loader for quoteEntity that reads the quoted post through the User's own client
// (usually from the cache, which VerifyQuote filled) and describes its author through the request's memo.
//
// RULE: Only a public or unlisted quoted post is embedded.  The document cache is shared by every User on the
// server, so a followers-only post that one User's client loaded would otherwise reach any User whose newsfeed
// holds a quote of it.  Anything else is "unauthorized", as Mastodon answers a quote the viewer cannot see.
func quotedStatusLoader(client streams.Client, factory *service.Factory, session data.Session, accounts *accountMemo) func(string) (object.Status, string) {

	return func(url string) (object.Status, string) {

		document, err := client.Load(url, ascache.WithStaleAllowed())

		if err != nil {
			return object.Status{}, model.QuoteStateDeleted
		}

		if !service.IsPubliclyVisible(document) {
			return object.Status{}, quoteStateUnauthorized
		}

		authorURL := document.AttributedTo().ID()

		if authorURL == "" {
			authorURL = document.ActorID()
		}

		account, found := accounts.get(authorURL, func() (object.Account, bool) {
			return loadAccount(client, factory, session, authorURL)
		})

		if !found {
			account = model.RemoteActorAccount(authorURL, "", "", time.Time{}, factory.Host())
		}

		return documentToStatus(document, account), model.QuoteStateAccepted
	}
}

// documentQuoteState returns what a post document quotes and the state Emissary knows for it: the state the
// User's newsfeed item recorded when there is one (VerifyQuote keeps it), and otherwise the unverified state
// read from the document itself, so a post reached outside the newsfeed never shows an unverified quote as
// accepted
func documentQuoteState(factory *service.Factory, session data.Session, userID primitive.ObjectID, document streams.Document) (string, string) {

	quote, state, _ := service.DocumentQuote(document)

	if quote == "" {
		return "", ""
	}

	if !userID.IsZero() {
		newsItem := model.NewNewsItem()
		if err := factory.NewsFeed().LoadByURL(session, userID, document.ID(), &newsItem); (err == nil) && (newsItem.QuoteState != "") {
			return newsItem.Quote, newsItem.QuoteState
		}
	}

	return quote, state
}

// remapRemoteQuote remaps the quoted status of a status another server's API answered, as remapRemoteStatus
// remaps the status itself, one level deep.  A quote whose quoted status cannot be remapped keeps its state
// and loses the status.
func remapRemoteQuote(quote *object.Quote) *object.Quote {

	if quote == nil {
		return nil
	}

	result := object.Quote{State: quote.State}

	if quote.QuotedStatus != nil {

		quoted := *quote.QuotedStatus
		quoted.Quote = nil
		quoted.QuoteApproval = nil

		if remapped, ok := remapRemoteStatus(quoted); ok {
			result.QuotedStatus = &remapped
		}
	}

	return &result
}
