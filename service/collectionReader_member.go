package service

import (
	"slices"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/uri"
	"github.com/rs/zerolog/log"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// CollectionMemberRead says what one run of the Member task did.  It carries counts only: never a post, and
// never the Users who saved a Collection.
type CollectionMemberRead struct {
	Skipped bool          // The task had nothing to do: switched off, lease lost, gone, or no longer wanted
	Failed  bool          // The read failed, and the account's row now holds the backoff
	Seen    int           // Outbox items read
	Kept    int           // Posts that passed CollectionPostAllowed
	Saved   int           // NewsItems made or extended, across every User
	Delay   time.Duration // For a 429, how long the host asked us to wait; zero otherwise
}

// ReadMember reads one account's outbox and saves its new public posts for every User whose saved Collection
// features it.  It re-checks, right now, that some saved Collection still names the account with its consent,
// and it takes the account's lease itself when it starts, so a task that waited in the queue past the lease
// Index gave it still runs.  Whatever the outcome of the read, the account's row records it (when to look
// again, how many failures in a row), so the returned error is only for the faults that leave the row
// untouched and are worth the queue trying again: the database failing.
func (service *CollectionReader) ReadMember(session data.Session, actorID string) (CollectionMemberRead, error) {

	const location = "service.CollectionReader.ReadMember"

	result := CollectionMemberRead{Skipped: true}
	settings := service.settings()

	if !settings.Enabled || !isReadableActorID(actorID) {
		return result, nil
	}

	row, found, err := service.loadRow(session, actorID)

	if err != nil {
		return result, derp.Wrap(err, location, "Loading row")
	}

	if !found || row.IsGone() {
		return result, nil
	}

	// RULE: The task takes its own lease, whatever the row holds.  Index only leases a row to queue the task,
	// and the queue keeps one task per account, so when a task waits longer than that lease a newer Index
	// cannot replace it, and a lease value carried in the task would never match again.  The take fails when
	// the account is not due, which is what makes a repeat of a finished task do nothing.
	leaseUntil := service.now().Unix() + int64(collectionReaderLease/time.Second)
	taken, err := queries.CollectionMemberTake(session.Context(), service.collection(session), actorID, service.now().Unix(), leaseUntil)

	if err != nil {
		return result, derp.Wrap(err, location, "Taking the account")
	}

	if !taken {
		return result, nil
	}

	row.LeaseUntil = leaseUntil

	sources, err := service.savedCollectionService.SourcesFor(session, actorID)

	if err != nil {
		return result, derp.Wrap(err, location, "Checking membership")
	}

	// RULE: Consent is re-checked on every read.  An account nobody's saved Collection features any more
	// (removed, refused, opted out, owner private or gone) is not read, and its bookkeeping goes with it.
	if len(sources) == 0 {

		if err := queries.CollectionMemberDelete(session.Context(), service.collection(session), actorID); err != nil {
			return result, derp.Wrap(err, location, "Clearing row")
		}

		return result, nil
	}

	now := service.now()
	result.Skipped = false

	actor, err := service.loadDocument(actorID)

	if err != nil {
		return service.recordFailure(session, row, result, err)
	}

	// The client stack turns a 410 into a Tombstone
	if actor.Type() == vocab.ObjectTypeTombstone {
		return service.recordGone(session, row, result)
	}

	if !actor.IsActor() || !uri.IsSameOrigin(actor.ID(), actorID) {
		return service.recordFailure(session, row, result, derp.BadRequest(location, "The document is not this actor", actorID))
	}

	read, err := service.readOutbox(actor, row, settings, now)

	if err != nil {
		return service.recordFailure(session, row, result, err)
	}

	result.Seen = read.seen
	result.Kept = len(read.posts)

	audiences, err := service.audiences(session, sources, now)

	if err != nil {
		return result, derp.Wrap(err, location, "Working out who is reading", actorID)
	}

	if service.afterAudiences != nil {
		service.afterAudiences()
	}

	// RULE: One read stores at most MaxSaved posts of an account for any one User, the newest.  The fan-out is
	// Users times posts, so this is what keeps a spammy account (or a Collection saved by thousands) from
	// flooding feeds.  The older posts are dropped for good: the stop point moves past them.
	posts := read.posts[:min(len(read.posts), settings.MaxSaved)]

	// Oldest first, so the feed's own order matches the order they were posted in
	for _, post := range slices.Backward(posts) {

		for _, audience := range audiences {

			saved, err := service.followingService.SaveCollectionNewsItem(session, audience.userID, post, audience.collectionIDs)

			if err != nil {
				return result, derp.Wrap(err, location, "Saving NewsItem", post.ID())
			}

			if saved {
				result.Saved++
			}
		}
	}

	// RULE: A User who unsaved while this read ran must not keep what it just wrote.  The audience was worked out
	// before the saves, and Unsave cleans the feed only once, so check again after writing and take back
	// anything the User no longer has a Collection for.  Whichever of the two runs last sees the other's work.
	if len(posts) > 0 {
		if err := service.dropUnsaved(session, audiences); err != nil {
			return result, derp.Wrap(err, location, "Checking who still saves", actorID)
		}
	}

	changes := bson.M{
		"failures":    0,
		"lastFetched": now.Unix(),
		"nextFetch":   now.Add(service.jitter(collectionReaderCadence)).Unix(),
	}

	// The stop point only moves forward
	if read.newestPublished > row.NewestPublished {
		changes["newestPublished"] = read.newestPublished
		changes["newestId"] = read.newestID
	}

	if err := service.finish(session, row, changes, bson.M{"resumeUrl": ""}); err != nil {
		return result, derp.Wrap(err, location, "Recording the read", actorID)
	}

	return result, nil
}

// dropUnsaved takes a Collection's posts off the feed of any User in the audience who no longer saves it
func (service *CollectionReader) dropUnsaved(session data.Session, audiences []collectionAudience) error {

	for _, audience := range audiences {

		stillSaved, err := service.savedCollectionService.SavedAmong(session, audience.userID, audience.collectionIDs)

		if err != nil {
			return derp.Wrap(err, "service.CollectionReader.dropUnsaved", "Checking saves")
		}

		for _, collectionID := range audience.collectionIDs {

			if stillSaved[collectionID] {
				continue
			}

			if _, err := service.savedCollectionService.removeFromFeeds(session, []primitive.ObjectID{audience.userID}, collectionID, nil); err != nil {
				return derp.Wrap(err, "service.CollectionReader.dropUnsaved", "Removing posts", collectionID)
			}
		}
	}

	return nil
}

// finish writes the outcome of a read to the account's row and lets go of the lease.  When another server has
// taken the row since, nothing is written and that is fine: the other server's read is the one that counts.
func (service *CollectionReader) finish(session data.Session, row model.CollectionMember, changes bson.M, clear bson.M) error {

	if _, err := queries.CollectionMemberFinish(session.Context(), service.collection(session), row.ActorID, row.LeaseUntil, changes, clear); err != nil {
		return derp.Wrap(err, "service.CollectionReader.finish", "Writing row", row.ActorID)
	}

	return nil
}

// recordFailure writes a failed read to the account's row by the error's kind, and returns what the task should
// report.  The row owns the retry clock, so a failure ends the task successfully: the queue's own retries are
// minutes apart and would hammer a host that is already in trouble.
//
//   - 429: the host is throttling.  The account waits as long as Retry-After says (held between a minute and
//     six hours), and the failure is not counted against the account.
//   - 410: the account is gone for good, and is not read again.
//   - anything else (a 4xx, a timeout, a 5xx, a refused connection): one more failure in a row, and the wait
//     before the next read doubles from thirty minutes up to a day, spread by a quarter either way.
func (service *CollectionReader) recordFailure(session data.Session, row model.CollectionMember, result CollectionMemberRead, err error) (CollectionMemberRead, error) {

	const location = "service.CollectionReader.recordFailure"

	now := service.now()
	result.Failed = true

	if isTooMany, delay := derp.IsTooManyRequests(err); isTooMany {

		delay = min(max(delay, collectionReaderRetryMin), collectionReaderRetryMax)
		result.Delay = delay

		log.Debug().Str("location", location).Dur("delay", delay).Msg("A member's server is throttling")

		return result, service.finish(session, row, bson.M{"nextFetch": now.Add(delay).Unix()}, nil)
	}

	if derp.IsGone(err) {
		return service.recordGone(session, row, result)
	}

	failures := row.Failures + 1
	delay := service.jitter(backoffDelay(failures))

	log.Debug().Str("location", location).Int("code", derp.ErrorCode(err)).Int("failures", failures).Dur("delay", delay).Msg("Could not read a member's outbox")

	return result, service.finish(session, row, bson.M{"failures": failures, "nextFetch": now.Add(delay).Unix()}, nil)
}

// recordGone marks an account that its server says no longer exists, so it is never read again
func (service *CollectionReader) recordGone(session data.Session, row model.CollectionMember, result CollectionMemberRead) (CollectionMemberRead, error) {

	result.Failed = true

	log.Debug().Str("location", "service.CollectionReader.recordGone").Msg("A member's account is gone")

	return result, service.finish(session, row, bson.M{"status": model.CollectionMemberStatusGone}, bson.M{"resumeUrl": ""})
}

// collectionAudience is one User who should see an account's posts, and the saved Collections that bring them
type collectionAudience struct {
	userID        primitive.ObjectID
	collectionIDs []string
}

// audiences works out who gets an account's posts: every User who saved a Collection that features it, with the
// ids of those Collections, minus any Collection whose owner blocks that User.  A blocked User must not have a
// feed filled from the owner's publication, and the Collection API refuses them the same way.
func (service *CollectionReader) audiences(session data.Session, sources []SavedMemberSource, now time.Time) ([]collectionAudience, error) {

	const location = "service.CollectionReader.audiences"

	type saved struct {
		collectionID string
		ownerID      primitive.ObjectID
	}

	bySaver := make(map[primitive.ObjectID][]saved)
	savers := make([]primitive.ObjectID, 0)

	for _, source := range sources {
		for _, saverID := range source.SaverIDs {

			if _, exists := bySaver[saverID]; !exists {
				savers = append(savers, saverID)
			}

			bySaver[saverID] = append(bySaver[saverID], saved{collectionID: source.CollectionID, ownerID: source.OwnerID})
		}
	}

	slices.SortFunc(savers, func(a, b primitive.ObjectID) int { return strings.Compare(a.Hex(), b.Hex()) })

	owners := make(map[primitive.ObjectID]model.User)
	result := make([]collectionAudience, 0, len(savers))

	for _, saverID := range savers {

		viewer := model.NewUser()

		if err := service.userService.LoadByID(session, saverID, &viewer); err != nil {

			// A User who is gone has no feed to fill
			if derp.IsNotFound(err) {
				continue
			}

			return nil, derp.Wrap(err, location, "Loading User")
		}

		candidates := make([]model.SuggestionCandidate, 0)
		ownerActors := make(map[primitive.ObjectID]string)

		for _, entry := range bySaver[saverID] {

			// Owners are the same few across every saver, so each is read once
			owner, exists := owners[entry.ownerID]

			if !exists {

				owner = model.NewUser()

				if err := service.userService.LoadByID(session, entry.ownerID, &owner); err != nil {

					if derp.IsNotFound(err) {
						continue
					}

					return nil, derp.Wrap(err, location, "Loading Collection owner")
				}

				owners[entry.ownerID] = owner
			}

			// Someone's own Collection is never refused them
			if entry.ownerID == saverID {
				continue
			}

			if _, listed := ownerActors[entry.ownerID]; !listed {
				ownerActors[entry.ownerID] = owner.ActivityPubURL()
				candidates = append(candidates, model.SuggestionCandidate{ActorID: owner.ActivityPubURL(), LocalUserID: owner.UserID})
			}
		}

		blocking := map[string]bool{}

		if len(candidates) > 0 {

			_, found, err := service.suggestionService.ViewerExclusions(session, &viewer, candidates, now)

			if err != nil {
				return nil, derp.Wrap(err, location, "Checking blocks")
			}

			blocking = found
		}

		collectionIDs := make([]string, 0, len(bySaver[saverID]))

		for _, entry := range bySaver[saverID] {

			if _, loaded := owners[entry.ownerID]; !loaded {
				continue
			}

			if blocking[ownerActors[entry.ownerID]] {
				continue
			}

			if !slices.Contains(collectionIDs, entry.collectionID) {
				collectionIDs = append(collectionIDs, entry.collectionID)
			}
		}

		if len(collectionIDs) > 0 {
			result = append(result, collectionAudience{userID: saverID, collectionIDs: collectionIDs})
		}
	}

	return result, nil
}

// outboxRead is what reading one outbox found
type outboxRead struct {
	posts           []streams.Document // Posts that may be shown, newest first
	seen            int                // Outbox items read
	newestPublished int64              // Unix seconds of the newest item seen (never one dated ahead of the clock): the next stop point
	newestID        string             // Id of that item
}

// readOutbox reads an actor's outbox from the newest item back, and returns the posts that may be shown.  The
// outbox, every page link, and every item it loads must be on the actor's own origin, because those links are
// remote data and would otherwise have this server fetch pages on another server's behalf.  The read ends at the
// first of: the stored stop point (an item already seen), a post older than the age limit, MaxItems items,
// MaxPages pages, a page that was already read, or the end of the outbox.  A 429 or a failure to read the first
// page fails the read; a later page that cannot be read just ends it.
func (service *CollectionReader) readOutbox(actor streams.Document, row model.CollectionMember, settings model.SavedCollectionReaderSettings, now time.Time) (outboxRead, error) {

	const location = "service.CollectionReader.readOutbox"

	read := outboxRead{posts: make([]streams.Document, 0)}
	origin := actor.ID()
	visited := make(map[string]bool)

	page, err := service.loadPage(actor.Outbox(), origin, visited)

	if err != nil {
		return read, derp.Wrap(err, location, "Loading outbox", origin)
	}

	// A collection's header names its first page
	if page.NotNil() && page.Items().IsNil() {
		if first := page.First(); first.NotNil() {

			if page, err = service.loadPage(first, origin, visited); err != nil {
				return read, derp.Wrap(err, location, "Loading first page", origin)
			}
		}
	}

	futureLimit := now.Add(tagFanOutMaxSkew)

	for pages := 0; page.NotNil() && (pages < settings.MaxPages); pages++ {

		for items := page.Items(); items.NotNil(); items = items.Tail() {

			if read.seen >= settings.MaxItems {
				return read, nil
			}

			read.seen++

			post, err := service.loadPost(items.Head(), origin)

			if err != nil {

				// The host is throttling, which every other item would meet too
				if isTooMany, _ := derp.IsTooManyRequests(err); isTooMany {
					return read, derp.Wrap(err, location, "Loading item", origin)
				}

				log.Debug().Str("location", location).Int("code", derp.ErrorCode(err)).Msg("Skipping an item that cannot be read")
				continue
			}

			if post.IsNil() {
				continue
			}

			// Reached what an earlier read already saw
			if (row.NewestID != "") && (post.ID() == row.NewestID) {
				return read, nil
			}

			published := post.Published()

			if !published.IsZero() {

				if (row.NewestPublished > 0) && (published.Unix() < row.NewestPublished) {
					return read, nil
				}

				if now.Sub(published) > collectionReaderMaxAge {
					return read, nil
				}

				if !published.After(futureLimit) && (published.Unix() > read.newestPublished) {
					read.newestPublished = published.Unix()
					read.newestID = post.ID()
				}
			}

			if CollectionPostAllowed(post, origin, now, collectionReaderMaxAge) {
				read.posts = append(read.posts, post)
			}
		}

		// The page cap is checked before the next page is fetched, so a cap of N costs N fetches and not N+1
		next := page.Next()

		if next.IsNil() || (pages+1 >= settings.MaxPages) {
			return read, nil
		}

		page, err = service.loadPage(next, origin, visited)

		if err != nil {

			if isTooMany, _ := derp.IsTooManyRequests(err); isTooMany {
				return read, derp.Wrap(err, location, "Loading next page", origin)
			}

			log.Debug().Str("location", location).Int("code", derp.ErrorCode(err)).Msg("Stopping at a page that cannot be read")
			return read, nil
		}
	}

	return read, nil
}

// loadPage returns the page a link names.  A link must be on the actor's origin and must not have been read
// already in this pass.  An inline page needs no fetch, and one with no id is accepted as it is.  Anything
// refused comes back as a nil document, except a cross-origin link, which is an error: a server that points its
// outbox elsewhere is not one to keep reading.
func (service *CollectionReader) loadPage(link streams.Document, origin string, visited map[string]bool) (streams.Document, error) {

	const location = "service.CollectionReader.loadPage"

	if link.IsNil() {
		return streams.NilDocument(), nil
	}

	id := link.ID()

	if id != "" {

		if !uri.IsSameOrigin(id, origin) {
			return streams.NilDocument(), derp.BadRequest(location, "A page is not on the actor's origin", id)
		}

		// A page that links back to one already read would loop
		if visited[id] {
			return streams.NilDocument(), nil
		}

		visited[id] = true
	}

	if !link.IsString() {
		return link, nil
	}

	page, err := service.loadDocument(id)

	if err != nil {
		return streams.NilDocument(), derp.Wrap(err, location, "Loading page", id)
	}

	return page, nil
}

// loadPost loads one outbox item and returns the post it carries.  A Create is unwrapped to its object, and the
// client stack has usually done that already.  An item or object that is not on the actor's origin is not fetched.
func (service *CollectionReader) loadPost(item streams.Document, origin string) (streams.Document, error) {

	const location = "service.CollectionReader.loadPost"

	id := item.ID()

	if id == "" {
		return streams.NilDocument(), nil
	}

	if !uri.IsSameOrigin(id, origin) {
		return streams.NilDocument(), nil
	}

	loaded, err := service.loadDocument(id)

	if err != nil {
		return streams.NilDocument(), derp.Wrap(err, location, "Loading item", id)
	}

	if loaded.Type() != vocab.ActivityTypeCreate {
		return loaded, nil
	}

	object := loaded.Object()

	if object.IsNil() {
		return streams.NilDocument(), nil
	}

	if !object.IsString() {
		return object, nil
	}

	if !uri.IsSameOrigin(object.ID(), origin) {
		return streams.NilDocument(), nil
	}

	post, err := service.loadDocument(object.ID())

	if err != nil {
		return streams.NilDocument(), derp.Wrap(err, location, "Loading object", object.ID())
	}

	return post, nil
}

// CollectionPostAllowed returns TRUE if a post an account's outbox holds may be shown to the Users who saved a
// Collection that features the account.  It is the rule for what a Collection may carry, and it is stricter than
// what a followed source is allowed, because these Users chose a publication and not the account:
//
//   - a post only (an Article, a Note and the like), never a boost, a Like, or any other activity
//   - written by the account itself, with an id on the account's own origin, so a post at
//     https://evil.example/n/1 cannot pose as the account's
//   - public: Public in `to`, so never unlisted, followers-only, or direct
//   - original: not a reply, since a reply is half of a conversation the reader never joined
//   - recent: published within maxAge, and no more than five minutes ahead of the clock, since a feed ranks by
//     publish date and a post dated next week would sit at the top for its whole retention
//
// It reads the document as the client stack yields it.  asnormalizer keeps no `to` or `cc`, only a `visibility`
// word, and isAddressedToPublic reads that word first, the same as the hashtag fan-out does.
func CollectionPostAllowed(post streams.Document, authorID string, now time.Time, maxAge time.Duration) bool {

	if !slices.Contains(tagFanOutObjectTypes, post.Type()) {
		return false
	}

	if (post.ID() == "") || (authorID == "") {
		return false
	}

	if !post.IsSameOrigin(authorID) {
		return false
	}

	if post.AttributedTo().ID() != authorID {
		return false
	}

	if post.InReplyTo().ID() != "" {
		return false
	}

	if !isAddressedToPublic(post) {
		return false
	}

	published := post.Published()

	if published.IsZero() || (now.Sub(published) > maxAge) || (published.Sub(now) > tagFanOutMaxSkew) {
		return false
	}

	return true
}
