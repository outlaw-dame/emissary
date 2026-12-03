package consumer

import (
	"strconv"
	"time"

	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
)

// CrawlContext backfills the cache for a document by crawling the links in its "context"
// property, falling back to the "InReplyTo" chain when the context cannot be read
func CrawlContext(factory *service.Factory, args mapof.Any) queue.Result {

	const location = "consumer.CrawlContext"

	// Collect parameters
	objectID := args.GetString("url")

	// Get an ActivityStreams client for the whole application
	client := factory.ActivityStream().AppClient()

	// Try to load the document (probably from the cache)
	document, err := client.Load(objectID)

	if err != nil {
		return requeue(derp.Wrap(err, location, "Loading document"))
	}

	// Start first with the document's conversation collections ("contextHistory", then "context").
	// RULE: An unreadable contextHistory falls back to context, which is often the readable one.
	for _, contextID := range contextCollectionIDs(document) {

		// Guarantee that we have a valid URL
		if !uri.IsValidURL(contextID) {
			continue
		}

		// Load the context collection (probably from the Interweb)
		context, err := client.Load(contextID)

		switch outcome, retryAfter := classifyContext(context, err); outcome {

		// A real collection is the whole point of this task
		case contextOutcomeBackfill:
			return backfillContext_Context(factory, args, client, context)

		// A rate limit is the host's throttle, so wait out the host's own Retry-After
		case contextOutcomeRateLimited:

			log.Debug().Str("location", location).Str("context", contextID).
				Dur("retryAfter", retryAfter).Msg("Rate limited by remote host")

			return queue.Requeue(retryAfter)
		}

		// RULE: Every other outcome is the remote's own and repeats identically on every
		// future crawl, so it is logged and never reported (BUG-150).  The next collection,
		// and then the InReplyTo crawl below, are this task's real answer to it.
		log.Debug().Str("location", location).Str("context", contextID).
			Int("code", derp.ErrorCode(err)).Msg("Skipping unreadable context")
	}

	// Otherwise, try to crawl the InReplyTo tree.  The signature collapses concurrent
	// climbs through the same document (the same thread arriving via many followers).
	if inReplyTo := document.InReplyTo().ID(); inReplyTo != "" {

		factory.Queue().NewTask(
			"CrawlUpReplyTree",
			mapof.Any{"hostname": factory.Hostname(), "url": inReplyTo},
			queue.WithSignature("CrawlUpReplyTree:"+factory.Hostname()+":"+inReplyTo),
		)
	}

	// No error => success!
	return queue.Success()
}

// contextOutcome names what a loaded "context" document means for the crawl
type contextOutcome int

const (
	// contextOutcomeSkip means the context is unusable, and the InReplyTo tree is the fallback.
	// It is first so that the zero value does the least, rather than starting a crawl.
	contextOutcomeSkip contextOutcome = iota

	// contextOutcomeBackfill means the context is a real collection, and is worth indexing
	contextOutcomeBackfill

	// contextOutcomeRateLimited means the HOST is throttling us, and nothing here is wrong
	contextOutcomeRateLimited
)

// classifyContext decides what a loaded "context" document means for the crawl, and how long
// to wait before trying again.  The duration is zero for every outcome except RateLimited.
func classifyContext(context streams.Document, err error) (contextOutcome, time.Duration) {

	// RULE: The error MUST be settled before the document is read.  A failed Load still
	// returns a usable Document, so asking IsCollection first answers from an empty value.
	if err != nil {

		// RULE: The 429 test comes first, and its duration is carried out rather than
		// recomputed.  derp reads the host's Retry-After header, falling back to one hour,
		// and never returns zero here -- so this can not spin against a throttling host.
		if isTooMany, retryAfter := derp.IsTooManyRequests(err); isTooMany {
			return contextOutcomeRateLimited, retryAfter
		}

		// RULE: Every other failure is the remote's own and repeats identically on every
		// future crawl.  A context answering HTML is reported as 502, so no class is exempt.
		return contextOutcomeSkip, 0
	}

	// A context that is not a collection is a normal document on the open fediverse,
	// not a failure.  There is simply nothing to backfill from it.
	if !context.IsCollection() {
		return contextOutcomeSkip, 0
	}

	return contextOutcomeBackfill, 0
}

// backfillContext_Context backfills one task's share of a context collection, and queues the
// next CrawlContext task with a cursor when the collection holds more than one task may read
func backfillContext_Context(factory *service.Factory, args mapof.Any, client streams.Client, context streams.Document) queue.Result {

	cursor := contextCursorFromArgs(args)

	backfill := contextBackfill{
		client: client,
		// RULE: A retry is signed by its URL, so a context that lists one dead link many times,
		// or many contexts that share it, queue one retry and not one per mention
		retry: func(url string) {
			factory.Queue().NewTask(
				"ReindexActivityStream",
				mapof.Any{"hostname": factory.Hostname(), "url": url},
				queue.WithDelayHours(1),
				queue.WithSignature("ReindexActivityStream:"+factory.Hostname()+":"+url),
			)
		},
	}

	next, more := backfill.run(context, cursor)

	// RULE: The chain of continuations is bounded too, because the "next" links are remote data
	if !more || (next.Round >= contextCrawlMaxRounds) {
		return queue.Success()
	}

	// The cursor is part of the signature, so a continuation never collides with the task that
	// queued it, while two crawls of the same thread reaching the same cursor still collapse.
	url := args.GetString("url")
	factory.Queue().NewTask(
		"CrawlContext",
		next.args(factory.Hostname(), url),
		queue.WithSignature("CrawlContext:"+factory.Hostname()+":"+url+":"+next.Page+":"+strconv.Itoa(next.Skip)),
	)

	return queue.Success()
}

/******************************************
 * Context Backfill
 ******************************************/

// contextCrawlMaxItems bounds the items one CrawlContext task reads from a context collection
const contextCrawlMaxItems = 500

// contextCrawlMaxPages bounds the pages one CrawlContext task reads from a context collection
const contextCrawlMaxPages = 10

// contextCrawlMaxRounds bounds the chain of CrawlContext continuations for one document, so a
// collection that never ends (or "next" links that cycle) cannot breed tasks forever
const contextCrawlMaxRounds = 20

// contextCursor says where a context backfill resumes: the page to load ("" is the context
// collection itself), the number of items on it already read, and how many tasks came before
type contextCursor struct {
	Page  string
	Skip  int
	Round int
}

// contextCursorFromArgs reads a cursor from a CrawlContext task's arguments
func contextCursorFromArgs(args mapof.Any) contextCursor {
	return contextCursor{
		Page:  args.GetString("contextPage"),
		Skip:  max(args.GetInt("contextSkip"), 0),
		Round: max(args.GetInt("contextRound"), 0),
	}
}

// args writes this cursor into the arguments of the CrawlContext task that resumes from it
func (cursor contextCursor) args(hostname string, url string) mapof.Any {
	return mapof.Any{
		"hostname":     hostname,
		"url":          url,
		"contextPage":  cursor.Page,
		"contextSkip":  cursor.Skip,
		"contextRound": cursor.Round,
	}
}

// contextBackfill reads the items of a context collection into the cache
type contextBackfill struct {
	client streams.Client   // Loads (and caches) each item
	retry  func(url string) // Schedules a later retry of an item that failed to load
}

// run backfills the context collection from the cursor, and reports the cursor to resume from
// when it stopped at a limit before the end of the collection.
//
// The read is order-agnostic.  FEP-f228 makes a context chronological, oldest first, so its
// top-level post (usually cached already) comes first, while older servers serve newest first.
// An item already in the cache costs one database read and is passed over; nothing stops at it.
func (backfill contextBackfill) run(context streams.Document, cursor contextCursor) (contextCursor, bool) {

	const location = "consumer.contextBackfill.run"

	// Where the next task would resume: the last page with an id, and the items read since it
	anchor := ""
	offset := 0
	page := context

	// RULE: Every page is read from the context's own origin.  The "first" and "next" links are
	// remote data, and a context that points them at another server would have this one fetch
	// pages there on its behalf.  Items may live anywhere; pages may not.
	origin := context.ID()

	// Resume from a page named by an earlier task
	if cursor.Page != "" {

		if !isContextPage(origin, cursor.Page) {
			return contextCursor{}, false
		}

		loaded, err := backfill.client.Load(cursor.Page)

		if err != nil {
			log.Debug().Str("location", location).Str("page", cursor.Page).Err(err).Msg("Skipping unreadable context page")
			return contextCursor{}, false
		}

		page = loaded
		anchor = cursor.Page
	}

	// A collection header starts at its first page.  LoadLink, because "first" may be a URL or
	// an inline page with no id.
	if first := page.First(); first.NotNil() {

		if !isContextPage(origin, first.ID()) {
			return contextCursor{}, false
		}

		page = first.LoadLink()

		if id := page.ID(); id != "" {
			anchor = id
		}
	}

	skip := cursor.Skip
	itemCount := 0
	sawEmptyPage := false

	for pageCount := 0; page.NotNil(); pageCount++ {

		// RULE: Bound the pages one task reads, and resume at the start of this one
		if pageCount >= contextCrawlMaxPages {
			return contextCursor{Page: anchor, Skip: offset, Round: cursor.Round + 1}, true
		}

		for items := page.Items(); items.NotNil(); items = items.Tail() {

			// Items an earlier task already read
			if skip > 0 {
				skip--
				offset++
				continue
			}

			// RULE: Bound the items one task reads, and resume at this item
			if itemCount >= contextCrawlMaxItems {
				return contextCursor{Page: anchor, Skip: offset, Round: cursor.Round + 1}, true
			}

			backfill.item(items.Head())
			itemCount++
			offset++
		}

		// Move to the next page, loading it when it is a URL
		next := page.Next()

		if next.NotNil() && !isContextPage(origin, next.ID()) {
			break
		}

		page = next.LoadLink()

		// RULE: Stop at a second empty page, so a WriteFreely-style loop of empty pages ends
		if page.Items().Len() == 0 {

			if sawEmptyPage {
				break
			}

			sawEmptyPage = true
		}

		// A page with an id is a place to resume from.  An inline page without one keeps
		// counting from the last page that had one.
		if id := page.ID(); id != "" {
			anchor = id
			offset = 0
		}
	}

	return contextCursor{}, false
}

// item loads one context item into the cache.  An item may be a post (a collection of posts) or a
// Create or Update of one (FEP-f228's collection of activities, used by Streams, Hubzilla, and
// Forte, and named by "contextHistory"); for an activity, the post is what is loaded, by its own
// id, so its own server answers for it rather than the embedded copy.
func (backfill contextBackfill) item(item streams.Document) {

	target := item

	// An embedded activity names its object directly
	if item.IsMap() && item.IsActivity() {

		if !isContextActivity(item) {
			return
		}

		target = item.Object()
	}

	targetID := target.ID()

	if targetID == "" {
		return
	}

	// Load the item, from the cache when it is there
	document, err := backfill.client.Load(targetID)

	if err != nil {
		backfill.retry(targetID)
		return
	}

	// A bare link that turned out to be an activity: load its object as well
	if document.IsActivity() {

		if !isContextActivity(document) {
			return
		}

		objectID := document.Object().ID()

		if (objectID == "") || (objectID == targetID) {
			return
		}

		if _, err := backfill.client.Load(objectID); err != nil {
			backfill.retry(objectID)
		}
	}
}

// isContextPage returns TRUE when a page of a context collection may be read: an inline page with
// no id, or one on the same origin as the collection itself
func isContextPage(origin string, pageID string) bool {
	return (pageID == "") || uri.IsSameOrigin(origin, pageID)
}

// isContextActivity returns TRUE for the activities whose object is a post in the conversation
func isContextActivity(activity streams.Document) bool {

	switch activity.Type() {
	case vocab.ActivityTypeCreate, vocab.ActivityTypeUpdate:
		return true
	}

	return false
}

// contextCollectionIDs returns the collections that hold a document's conversation, in the order
// they are read.  FEP-f228 reads "contextHistory" (a collection of activities) before "context" (a
// collection of posts).
func contextCollectionIDs(document streams.Document) []string {

	result := make([]string, 0, 2)

	if contextHistory := document.Get(propertyContextHistory).ID(); contextHistory != "" {
		result = append(result, contextHistory)
	}

	if context := document.Context(); (context != "") && ((len(result) == 0) || (result[0] != context)) {
		result = append(result, context)
	}

	return result
}

// propertyContextHistory names the collection of a conversation's activities (FEP-f228)
const propertyContextHistory = "contextHistory"
