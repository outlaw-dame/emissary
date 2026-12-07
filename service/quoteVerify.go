package service

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/ascache"
	"github.com/EmissarySocial/emissary/tools/asnormalizer"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskVerifyQuote checks whether the author of a post that a newsfeed item quotes consented to the quote
// (FEP-044f's stamp, or FEP-dd4b's shares collection), and records the answer on the item.  It reads from other
// servers, so it runs as a task, queued post-commit.
const TaskVerifyQuote = "VerifyQuote"

// dd4bSharesMaxPages bounds how many pages of a quoted post's shares collection one verification reads
const dd4bSharesMaxPages = 50

// dd4bSharesMaxItems bounds how many shares one verification reads.  A hostile collection cannot make a
// verification read more, and a post that has more shares than this is left "pending" and logged (dd4bConsent),
// never treated as having no consent on record.
const dd4bSharesMaxItems = 2000

// dd4bSharesMinAge is the shortest time between two reads of one shares collection from its origin.  Pages are
// always reloaded past the shared cache, so a share that was added or removed is seen, and this cooldown (the
// client's own) keeps a burst of verifications from hammering the origin.
const dd4bSharesMinAge = time.Minute

// shouldVerifyQuote returns TRUE when a saved newsfeed item's quote needs checking: it names one that can be
// verified, and the save brought something new, or the post was just fetched (an Update can change the stamp)
func (service *Following) shouldVerifyQuote(newsItem model.NewsItem, save newsItemSaveResult, document streams.Document) bool {

	if (newsItem.Quote == "") || (newsItem.QuoteState != model.QuoteStatePending) {
		return false
	}

	return (save != newsItemUnchanged) || !ascache.FromCache(document)
}

// queueVerifyQuote queues TaskVerifyQuote for one User's newsfeed item, post-commit.  The signature names the
// User, the post, the quote, and the stamp, so the same post reaching the User through several sources is
// checked once, and an edit that names a new stamp is checked again.
func (service *Following) queueVerifyQuote(session data.Session, userID primitive.ObjectID, newsItem model.NewsItem) {

	postcommit.Publish(session, service.queue, TaskVerifyQuote, mapof.Any{
		"hostname": service.hostname,
		"userId":   userID.Hex(),
		"url":      newsItem.URL,
	}, queue.WithSignature(TaskVerifyQuote+":"+service.hostname+":"+userID.Hex()+":"+shortHash(newsItem.URL+" "+newsItem.Quote+" "+newsItem.QuoteAuthorization)))
}

// VerifyQuote checks the quote of one User's newsfeed item and records what it found (model.QuoteState*).  It
// loads the quoting post again through the User's own client, so the answer always describes the post as it
// is now, and writes with one conditional update on the item, so it needs no transaction.
func (service *NewsFeed) VerifyQuote(session data.Session, client streams.Client, userID primitive.ObjectID, url string) error {

	const location = "service.NewsFeed.VerifyQuote"

	post, err := client.Load(url)

	if err != nil {
		return derp.Wrap(err, location, "Loading quoting post", url)
	}

	quote, state, stamp := newsItemQuote(post)

	if state == model.QuoteStatePending {
		state, err = VerifyQuoteState(client.Load, post)

		if err != nil {
			return derp.Wrap(err, location, "Verifying quote", url)
		}
	}

	return service.SetQuoteState(session, userID, url, quote, state, stamp)
}

// SetQuoteState records a newsfeed item's quote and whether its author consented, with one update on the item,
// which applies only while the item is still pending
func (service *NewsFeed) SetQuoteState(session data.Session, userID primitive.ObjectID, url string, quote string, state string, stamp string) error {

	// RULE: Only an item that is still pending takes the answer.  A verification that loaded the stamp before a
	// Delete of it arrived must not turn "revoked" back into "accepted", and no server can win that race in
	// memory, so the condition is part of the update.
	criteria := exp.Equal("userId", userID).AndEqual("url", url).AndEqual("deleteDate", 0).AndEqual("quoteState", model.QuoteStatePending)

	update := bson.M{"$set": bson.M{
		"quote":              quote,
		"quoteState":         state,
		"quoteAuthorization": stamp,
	}}

	if err := queries.RawUpdate(session.Context(), service.collection(session), criteria, update); err != nil {
		return derp.Wrap(err, "service.NewsFeed.SetQuoteState", "Updating quote state", userID)
	}

	return nil
}

// RevokeQuoteAuthorization marks every newsfeed item of one User that relies on a stamp as revoked, because a
// Delete of the stamp arrived from its author's server (FEP-044f: "MUST subsequently consider the quote post
// unapproved").  The caller binds the stamp to the sender's origin.
func (service *NewsFeed) RevokeQuoteAuthorization(session data.Session, userID primitive.ObjectID, stamp string) error {

	if stamp == "" {
		return nil
	}

	criteria := exp.Equal("userId", userID).AndEqual("quoteAuthorization", stamp).AndEqual("deleteDate", 0)

	if err := queries.RawUpdate(session.Context(), service.collection(session), criteria, bson.M{"$set": bson.M{"quoteState": model.QuoteStateRevoked}}); err != nil {
		return derp.Wrap(err, "service.NewsFeed.RevokeQuoteAuthorization", "Revoking quotes", userID)
	}

	return nil
}

// RevokeQuoteAuthorizationForAll marks every User's newsfeed items that rely on one stamp as revoked.  A local
// author's revocation calls it, because the Delete it sends reaches only other servers, and this server's own
// readers would otherwise keep showing the quote as approved until their item is verified again.
func (service *NewsFeed) RevokeQuoteAuthorizationForAll(session data.Session, stamp string) error {

	if stamp == "" {
		return nil
	}

	criteria := exp.Equal("quoteAuthorization", stamp).AndEqual("deleteDate", 0)

	if err := queries.RawUpdate(session.Context(), service.collection(session), criteria, bson.M{"$set": bson.M{"quoteState": model.QuoteStateRevoked}}); err != nil {
		return derp.Wrap(err, "service.NewsFeed.RevokeQuoteAuthorizationForAll", "Revoking quotes", stamp)
	}

	return nil
}

// RevokeQuoteAnnounceForAll marks every User's newsfeed item for one FEP-dd4b quote (an Announce with
// commentary) of `quoted` as revoked, because the quoted author, on this server, took it out of the shares
// collection that was its consent
func (service *NewsFeed) RevokeQuoteAnnounceForAll(session data.Session, announceURL string, quoted string) error {

	if (announceURL == "") || (quoted == "") {
		return nil
	}

	criteria := exp.Equal("url", announceURL).AndEqual("quote", quoted).AndEqual("deleteDate", 0)

	if err := queries.RawUpdate(session.Context(), service.collection(session), criteria, bson.M{"$set": bson.M{"quoteState": model.QuoteStateRevoked}}); err != nil {
		return derp.Wrap(err, "service.NewsFeed.RevokeQuoteAnnounceForAll", "Revoking quotes", announceURL)
	}

	return nil
}

// VerifyQuoteState returns whether the author of the post a quoting post names consented to the quote, as
// FEP-044f says to verify a third party's quote:
//
//   - the quoted post is gone (404 or 410): "deleted"
//   - the two posts have the same author, each on that author's own origin (a self-quote): "accepted"
//   - FEP-dd4b: the quoted author's `shares` collection lists the Announce: "accepted"; otherwise "pending"
//   - FEP-044f with no `quoteAuthorization`: "pending"
//   - the stamp is gone (404 or 410): "revoked"
//   - the stamp is on the quoted author's origin (its authenticity, BUG-223), is a `QuoteAuthorization`, and
//     names this quote, the quoted post, and the quoted post's author: "accepted"; otherwise "rejected"
//
// `load` is the User's own client, so the User's rules apply to everything read.  A 429 or a server error is
// returned, so the task can try again.
func VerifyQuoteState(load func(url string, options ...any) (streams.Document, error), post streams.Document) (string, error) {

	const location = "service.VerifyQuoteState"

	quoteURL, _, stampURL := newsItemQuote(post)

	if quoteURL == "" {
		return "", nil
	}

	quoted, err := load(quoteURL)

	if err != nil {

		if isGone(err) {
			return model.QuoteStateDeleted, nil
		}

		return "", derp.Wrap(err, location, "Loading quoted post", quoteURL)
	}

	quotedAuthor := quoted.AttributedTo().ID()
	quoterID := post.AttributedTo().ID()

	if IsQuoteAnnounce(post) {
		quoterID = post.ActorID()
	}

	// A self-quote needs no consent.  RULE: Both posts must be on their author's own origin, or any server
	// could publish a "quote" whose attributedTo names the quoted author and have it shown as approved.
	if (quotedAuthor != "") && (quotedAuthor == quoterID) && sameOrigin(post.ID(), quoterID) && sameOrigin(quoted.ID(), quotedAuthor) {
		return model.QuoteStateAccepted, nil
	}

	if IsQuoteAnnounce(post) {
		return dd4bConsent(load, quoted, post.ID())
	}

	if stampURL == "" {
		return model.QuoteStatePending, nil
	}

	// RULE: A stamp is authentic only on the quoted author's own origin
	if !sameOrigin(stampURL, quotedAuthor) {
		return model.QuoteStateRejected, nil
	}

	stamp, err := load(stampURL)

	if err != nil {

		if isGone(err) {
			return model.QuoteStateRevoked, nil
		}

		if !isRetryable(err) {
			return model.QuoteStateRejected, nil
		}

		return "", derp.Wrap(err, location, "Loading QuoteAuthorization", stampURL)
	}

	if isValidQuoteAuthorization(stamp, stampURL, post.ID(), quoted.ID(), quotedAuthor) {
		return model.QuoteStateAccepted, nil
	}

	return model.QuoteStateRejected, nil
}

// isValidQuoteAuthorization applies FEP-044f's four checks to a loaded stamp
func isValidQuoteAuthorization(stamp streams.Document, stampURL string, quotePostID string, quotedID string, quotedAuthor string) bool {

	switch stamp.Type() {
	case vocab.ObjectTypeQuoteAuthorization, "https://w3id.org/fep/044f#QuoteAuthorization":
	default:
		return false
	}

	if stamp.ID() != stampURL {
		return false
	}

	if stamp.InteractingObject().ID() != quotePostID {
		return false
	}

	if stamp.InteractionTarget().ID() != quotedID {
		return false
	}

	return (quotedAuthor != "") && (stamp.AttributedTo().ID() == quotedAuthor)
}

// dd4bConsent returns "accepted" when the quoted post's `shares` collection, on the quoted post's own origin,
// lists the Announce (FEP-dd4b's consent), and "pending" when it does not.  Pages are read past the shared
// cache (dd4bSharesMinAge) up to dd4bSharesMaxPages and dd4bSharesMaxItems.  A collection that is missing,
// refused, or gone is "pending", as is one that is longer than the limits (and that is logged, because the
// Announce may be further down).  A 429, a server error, or a timeout is returned instead, so the task
// retries with backoff, as it does for a stamp.
func dd4bConsent(load func(url string, options ...any) (streams.Document, error), quoted streams.Document, announceID string) (string, error) {

	const location = "service.dd4bConsent"

	sharesURL := quoted.Shares().ID()

	if (sharesURL == "") || !sameOrigin(sharesURL, quoted.ID()) {
		return model.QuoteStatePending, nil
	}

	pageURL := sharesURL
	read := 0

	for pageIndex := 0; pageIndex < dd4bSharesMaxPages; pageIndex++ {

		page, err := load(pageURL, ascache.WithWriteOnly(), ascache.WithMinAge(dd4bSharesMinAge))

		if err != nil {

			if !isRetryable(err) {
				return model.QuoteStatePending, nil
			}

			return "", derp.Wrap(err, location, "Loading shares", pageURL)
		}

		for item := range page.Items().Range() {

			if item.ID() == announceID {
				return model.QuoteStateAccepted, nil
			}

			if read++; read >= dd4bSharesMaxItems {
				log.Warn().Str("location", location).Str("shares", sharesURL).Msg("Stopped reading a shares collection at its item limit; the quote stays pending")
				return model.QuoteStatePending, nil
			}
		}

		// A collection's own page is the first one, which names where the pages continue
		next := page.First().ID()

		if (pageIndex > 0) || (next == "") {
			next = page.Next().ID()
		}

		if next == "" {
			return model.QuoteStatePending, nil
		}

		if !sameOrigin(next, quoted.ID()) {
			return model.QuoteStatePending, nil
		}

		pageURL = next
	}

	log.Warn().Str("location", location).Str("shares", sharesURL).Msg("Stopped reading a shares collection at its page limit; the quote stays pending")
	return model.QuoteStatePending, nil
}

// isRetryable returns TRUE when a load failed in a way that may not repeat: a 429, a server error, or a
// timeout.  A 4xx other than 429 is the origin's answer, and asking again gets the same one.
func isRetryable(err error) bool {
	return !derp.IsClientError(err) || isTooManyRequests(err)
}

// IsPubliclyVisible returns TRUE when a loaded post is public or unlisted, so it may be shown to anyone: its
// `visibility` word (asnormalizer keeps only that on a post loaded through the client stack), or else its own
// addressing.  A post that names no audience at all is NOT public here, unlike the Mastodon API's display
// default, because this decides whether one viewer may see what another viewer loaded into the shared cache.
func IsPubliclyVisible(document streams.Document) bool {

	visibility := document.Get("visibility").String()

	if visibility == "" {
		visibility = asnormalizer.Visibility(document, "")
	}

	switch visibility {
	case "public", "unlisted":
		return true
	}

	return false
}

// isGone returns TRUE when a load failed because the document no longer exists
func isGone(err error) bool {
	code := derp.ErrorCode(err)
	return (code == 404) || (code == 410)
}

// IsQuoteAuthorizationType returns TRUE for FEP-044f's QuoteAuthorization type, compact or full
func IsQuoteAuthorizationType(value string) bool {
	return (value == vocab.ObjectTypeQuoteAuthorization) || (value == "https://w3id.org/fep/044f#QuoteAuthorization")
}

// DocumentQuote returns the post a document quotes, the state its quote starts in before verification (pending,
// or legacy for a property older than FEP-044f), and the FEP-044f stamp it names.  It fetches nothing.
func DocumentQuote(document streams.Document) (string, string, string) {
	return newsItemQuote(document)
}
