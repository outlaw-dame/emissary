package service

import (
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
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TaskVerifyQuote checks whether the author of a post that a newsfeed item quotes consented to the quote
// (FEP-044f's stamp, or FEP-dd4b's shares collection), and records the answer on the item.  It reads from other
// servers, so it runs as a task, queued post-commit.
const TaskVerifyQuote = "VerifyQuote"

// dd4bSharesMaxPages bounds how many pages of a quoted post's shares collection one verification reads
const dd4bSharesMaxPages = 3

// dd4bSharesMaxItems bounds how many shares one verification reads
const dd4bSharesMaxItems = 300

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

// SetQuoteState records a newsfeed item's quote and whether its author consented, with one update on the item
func (service *NewsFeed) SetQuoteState(session data.Session, userID primitive.ObjectID, url string, quote string, state string, stamp string) error {

	criteria := exp.Equal("userId", userID).AndEqual("url", url).AndEqual("deleteDate", 0)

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
		return dd4bConsent(load, quoted, post.ID()), nil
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

		if derp.IsClientError(err) && !isTooManyRequests(err) {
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
// lists the Announce (FEP-dd4b's consent), reading at most a few pages, and "pending" otherwise
func dd4bConsent(load func(url string, options ...any) (streams.Document, error), quoted streams.Document, announceID string) string {

	sharesURL := quoted.Shares().ID()

	if (sharesURL == "") || !sameOrigin(sharesURL, quoted.ID()) {
		return model.QuoteStatePending
	}

	page, err := load(sharesURL)

	if err != nil {
		return model.QuoteStatePending
	}

	read := 0

	for pageIndex := 0; pageIndex < dd4bSharesMaxPages; pageIndex++ {

		for item := range page.Items().Range() {

			if item.ID() == announceID {
				return model.QuoteStateAccepted
			}

			if read++; read >= dd4bSharesMaxItems {
				return model.QuoteStatePending
			}
		}

		next := page.First().ID()

		if (pageIndex > 0) || (next == "") {
			next = page.Next().ID()
		}

		if (next == "") || !sameOrigin(next, quoted.ID()) {
			return model.QuoteStatePending
		}

		if page, err = load(next); err != nil {
			return model.QuoteStatePending
		}
	}

	return model.QuoteStatePending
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
