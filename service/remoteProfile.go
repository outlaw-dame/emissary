package service

import (
	"slices"
	"strings"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
	"github.com/benpate/uri"
)

// RemoteProfile keeps what Qwerty knows about accounts on other servers that it might recommend
type RemoteProfile struct {
	activityService *ActivityStream
	domainService   *Domain
	recommendation  *Recommendation
	hostname        string
	userAgent       string
	queue           *queue.Queue
}

// NewRemoteProfile returns a fully initialized RemoteProfile service
func NewRemoteProfile() RemoteProfile {
	return RemoteProfile{}
}

// Refresh updates any stateful data that is cached inside this service.
func (service *RemoteProfile) Refresh(factory *Factory) {
	service.activityService = factory.ActivityStream()
	service.domainService = factory.Domain()
	service.recommendation = factory.Recommendation()
	service.hostname = factory.Hostname()
	service.userAgent = factory.Hostname() + " /Emissary@v" + factory.Version() + " (https://emissary.social)"
	service.queue = factory.Queue()
}

// Close stops any background processes controlled by this service
func (service *RemoteProfile) Close() {
	// Nothing to do here.
}

func (service *RemoteProfile) collection(session data.Session) data.Collection {
	return session.Collection("RemoteProfile")
}

// remoteProfileMaxFeaturedTags and remoteProfileMaxPins bound what is read from another server, as
// Mastodon bounds what it accepts (FeaturedTag::LIMIT, StatusPinValidator::PIN_LIMIT)
const (
	remoteProfileMaxFeaturedTags = 10
	remoteProfileMaxPins         = 5
)

// Queue asks for an actor's profile to be read and saved, with the source that suggested it.  The task is
// signed by actor AND source, so one source listing an account twice queues it once, while two sources
// listing it queue a task each, and each records its own entry.  It is published after the caller's
// transaction commits.
func (service *RemoteProfile) Queue(session data.Session, actorID string, source model.RemoteProfileSource) {

	if actorID == "" {
		return
	}

	postcommit.Publish(session, service.queue, "RefreshRemoteProfile", mapof.Any{
		"hostname": service.hostname,
		"actorId":  actorID,
		"source":   source.Name,
		"reason":   source.Reason,
		"rank":     source.Rank,
	}, queue.WithSignature("RefreshRemoteProfile:"+service.hostname+":"+actorID+":"+source.Name))
}

// remoteProfileRequeueAfter is how long an actor queued for a read is left alone before it may be queued
// again.  An actor that cannot be read (gone, refusing, or failing) is never stored, so without this a caller
// that queues "the first unread accounts" would queue the same dead ones on every request, forever, and never
// reach the rest.
const remoteProfileRequeueAfter = 24 * time.Hour

// remoteProfileQueued returns the RemoteProfileQueued collection, one row per actor queued for a read
func (service *RemoteProfile) remoteProfileQueued(session data.Session) data.Collection {
	return session.Collection("RemoteProfileQueued")
}

// QueueUnread queues a read of at most maxQueued of the provided actors, in their order, skipping every actor
// that any server queued within remoteProfileRequeueAfter.  Each queued actor is claimed first with one atomic
// write (queries.ClaimRemoteProfileQueue), so two servers serving the same list at once queue each actor once,
// and the next request moves on to the actors after them.  It returns how many it queued.
func (service *RemoteProfile) QueueUnread(session data.Session, actorIDs []string, source model.RemoteProfileSource, maxQueued int, now time.Time) (int, error) {

	const location = "service.RemoteProfile.QueueUnread"

	if (len(actorIDs) == 0) || (maxQueued <= 0) {
		return 0, nil
	}

	cutoff := now.Add(-remoteProfileRequeueAfter).Unix()
	collection := service.remoteProfileQueued(session)

	recent, err := queries.RemoteProfileQueuedRecently(session.Context(), collection, actorIDs, cutoff)

	if err != nil {
		return 0, derp.Wrap(err, location, "Reading queued actors")
	}

	queued := 0

	// RULE: Claims are bounded too, so a list that loses every race costs a fixed number of writes
	for attempts := 0; (attempts < maxQueued*2) && (queued < maxQueued) && (len(actorIDs) > 0); {

		actorID := actorIDs[0]
		actorIDs = actorIDs[1:]

		if (actorID == "") || recent[actorID] {
			continue
		}

		attempts++
		claimed, err := queries.ClaimRemoteProfileQueue(session.Context(), collection, actorID, now.Unix(), cutoff)

		if err != nil {
			return queued, derp.Wrap(err, location, "Claiming actor", actorID)
		}

		if claimed {
			service.Queue(session, actorID, source)
			queued++
		}
	}

	return queued, nil
}

// RefreshFromActor reads an actor, its featured hashtags, and its pinned posts, and saves what they say.  The
// actor's own document is the only authority on consent: a directory that lists an account is never read for
// discoverable or indexable.  Every read goes through the client that loaded the actor, and its SSRF policy.
//
// It makes network requests, so the caller passes a plain session, never a transaction.
func (service *RemoteProfile) RefreshFromActor(session data.Session, actor streams.Document, source *model.RemoteProfileSource) (model.RemoteProfile, error) {

	const location = "service.RemoteProfile.RefreshFromActor"

	profile := model.NewRemoteProfile()
	profile.ApplyActor(actor)
	profile.FetchedDate = time.Now().Unix()

	if profile.ActorID == "" {
		return profile, derp.BadRequest(location, "Actor has no id")
	}

	// RULE: An opt-out marker among its featured hashtags refuses the account like one in its bio.  This is a
	// consent check, so the names are read even when the account is otherwise not recommendable: at most
	// ten, and only from the actor's own server.
	tagNames := readFeaturedTagNames(actor)

	for _, name := range tagNames {
		profile.AddOptOutMarkers(model.OptOutMarker(name))
	}

	// RULE: Activity is read only from an account that consents, because reading it costs up to three more
	// requests to the actor's server.  An account whose outbox cannot be read is not active.
	// The languages it writes in come from its own name and bio, and from the same outbox pages, at no extra cost.
	languages := model.RemoteProfileLanguageCounter{}
	languages.AddActor(actor)

	if profile.HasConsent() {
		profile.ActiveUntil = readOutboxActivity(actor, time.Now(), languages)
	}

	// RULE: Signals are read and kept only for an account that may be recommended.  Anything else is saved
	// with its decisions alone (see Redact), so nothing that shows or describes it is stored.
	if profile.IsRecommendable() {
		profile.FeaturedTags = interestTags(tagNames)
		profile.PinnedIDs = readPinnedIDs(actor)
		profile.Languages = languages.Languages()
	} else {
		profile.Redact()
	}

	if err := queries.UpsertRemoteProfile(session.Context(), service.collection(session), &profile, source, time.Now().UnixMilli()); err != nil {
		return profile, derp.Wrap(err, location, "Saving RemoteProfile", profile.ActorID)
	}

	// RULE: An account that now refuses to be recommended, has moved, or is gone is no longer carried by a saved
	// Collection, so what the reader stored of it goes now, not when the Index task's rotating check arrives
	if profile.RefusesRecommendation() || profile.IsUnavailable || (profile.MovedTo != "") {
		service.reconcileFeaturing(session, profile.ActorID)
	}

	// RULE: An account that says it moved is replaced on the lists that name it, once the move checks out.  This
	// runs on every read, not only the one that first saw the move, so a task that was lost is queued again by
	// the next read.  The task trusts nothing here: it reads the account again itself.
	if (profile.MovedTo != "") && (service.recommendation != nil) {
		service.recommendation.QueueFollowMove(session, profile.ActorID)
	}

	return profile, nil
}

// MarkUnavailable records that an actor's server answered a refusal (401, 403, 404, or 410), so an account
// that is gone, or now refuses to be read, stops being recommended.  Only a profile already stored is
// changed, and only by a fetch at least as new as the one that wrote it.
func (service *RemoteProfile) MarkUnavailable(session data.Session, actorID string, statusCode int) error {

	const location = "service.RemoteProfile.MarkUnavailable"

	if err := queries.MarkRemoteProfileUnavailable(session.Context(), service.collection(session), actorID, statusCode, time.Now().Unix(), time.Now().UnixMilli()); err != nil {
		return derp.Wrap(err, location, "Marking RemoteProfile unavailable", actorID)
	}

	// RULE: An account that is gone is no longer carried by a saved Collection (see RefreshFromActor)
	service.reconcileFeaturing(session, actorID)

	return nil
}

// reconcileFeaturing queues the removal of an account's stored posts from the lists that carry it
func (service *RemoteProfile) reconcileFeaturing(session data.Session, actorID string) {

	if service.recommendation != nil {
		service.recommendation.ReconcileFeaturing(session, actorID)
	}
}

// remoteProfileOutboxPages bounds how many pages of an outbox are read for activity; Mastodon writes twenty
// activities to a page
const remoteProfileOutboxPages = 3

// remoteProfileMaxSkew is how far ahead of this server's clock an activity may be dated and still count
const remoteProfileMaxSkew = 5 * time.Minute

// readActiveUntil reads the newest pages of an actor's outbox and returns model.RemoteProfileActiveUntil for
// its public posts (Create) and boosts (Announce) published within RemoteProfileActiveWindow before `now`.
// It stops once both counts are met or the activities are older than the window.  Pages are read only from
// the actor's own host, and an activity is read only when it is embedded, so no item costs a request.  An
// activity dated in the future (past a little clock skew) is ignored, so it cannot keep an account active.
func readActiveUntil(actor streams.Document, now time.Time) int64 {
	return readOutboxActivity(actor, now, nil)
}

// readOutboxActivity is readActiveUntil, and also counts the languages of every embedded item on the pages it
// reads into `languages` (when not nil).  Languages cost no request of their own: they come from the same
// pages, which are read only as far as activity needs.
func readOutboxActivity(actor streams.Document, now time.Time, languages model.RemoteProfileLanguageCounter) int64 {

	oldest := now.Add(-model.RemoteProfileActiveWindow).Unix()
	newest := now.Add(remoteProfileMaxSkew).Unix()

	posts := make([]int64, 0, model.RemoteProfileMinPosts)
	boosts := make([]int64, 0, model.RemoteProfileMinBoosts)

	outbox, ok := loadSameHost(actor, actor.Get("outbox"))

	if !ok {
		return 0
	}

	// The collection's items, or else its first page
	page := outbox

	if items := outbox.Items(); items.IsNil() || (items.Len() == 0) {
		if page, ok = loadSameHost(actor, outbox.First()); !ok {
			return 0
		}
	}

	for pageNumber := range remoteProfileOutboxPages {

		reachedOlder := false

		for item := range page.Items().Range() {

			// RULE: Only an embedded activity is read; any getter on a bare URL would load it
			if !item.IsMap() {
				continue
			}

			// A post's language is the author's; a boost's is someone else's, so only a Create counts
			if (languages != nil) && (item.Type() == "Create") {
				languages.AddActivity(item)
			}

			published := item.Published().Unix()

			if item.Published().IsZero() || (published > newest) {
				continue
			}

			if published < oldest {
				reachedOlder = true
				continue
			}

			switch item.Type() {
			case "Create":
				posts = append(posts, published)
			case "Announce":
				boosts = append(boosts, published)
			}
		}

		if (len(posts) >= model.RemoteProfileMinPosts) || (len(boosts) >= model.RemoteProfileMinBoosts) || reachedOlder {
			break
		}

		// The last page allowed is never followed by a fetch of the next
		if pageNumber == remoteProfileOutboxPages-1 {
			break
		}

		if page, ok = loadSameHost(actor, page.Next()); !ok {
			break
		}
	}

	return model.RemoteProfileActiveUntil(posts, boosts)
}

// interestTags returns featured hashtag names as interests: normalized, each once, and never an opt-out marker
func interestTags(names []string) []string {

	result := make([]string, 0, len(names))
	seen := make(map[string]bool, len(names))

	for _, name := range names {

		tag := model.ToToken(name)

		if (tag == "") || seen[tag] || model.IsOptOutMarker(name) {
			continue
		}

		seen[tag] = true
		result = append(result, tag)
	}

	return result
}

// readFeaturedTagNames reads the names of an actor's featured hashtags (Mastodon's featuredTags collection), at
// most ten, as written.  Like Mastodon, it keeps only Hashtag items and ignores their links.  An actor without
// the collection falls back to the Hashtags in its featured collection, as Mastodon does.
func readFeaturedTagNames(actor streams.Document) []string {

	result := make([]string, 0, remoteProfileMaxFeaturedTags)

	collection := actor.Get("featuredTags")

	if collection.IsNil() {
		collection = actor.Get("featured")
	}

	for _, item := range loadCollectionItems(actor, collection, remoteProfileMaxFeaturedTags*3) {

		// RULE: Only an embedded object is read.  Every getter on a bare URL loads it, so a collection of
		// links would cost a request per item, to wherever the links point.
		if !item.IsMap() || (item.Type() != "Hashtag") {
			continue
		}

		if name := item.Name(); name != "" {
			result = append(result, name)
		}

		if len(result) == remoteProfileMaxFeaturedTags {
			break
		}
	}

	return result
}

// readPinnedIDs reads the IDs of an actor's pinned posts (Mastodon's featured collection), at most five, and
// only those on the actor's own server, as Mastodon accepts them.  A bare URL is taken as the post's id, and
// is never loaded.
func readPinnedIDs(actor streams.Document) []string {

	result := make([]string, 0, remoteProfileMaxPins)

	for _, item := range loadCollectionItems(actor, actor.Get("featured"), remoteProfileMaxPins*3) {

		var id string

		switch {

		case item.IsString():
			// Get("id") on a string returns the string itself, with no request
			id = item.ID()

		case item.IsMap():
			if item.Type() == "Hashtag" {
				continue
			}
			id = item.ID()

		default:
			continue
		}

		if (id != "") && uri.IsSameOrigin(id, actor.ID()) {
			result = append(result, id)
		}

		if len(result) == remoteProfileMaxPins {
			break
		}
	}

	return result
}

// loadCollectionItems loads a collection (or its first page) and returns at most `limit` of its items,
// without fetching the items themselves.  A collection or page named by URL is fetched only from the actor's
// own host, as Mastodon refuses one whose host does not match; an embedded one is used as delivered.
func loadCollectionItems(actor streams.Document, collection streams.Document, limit int) []streams.Document {

	loaded, ok := loadSameHost(actor, collection)

	if !ok {
		return nil
	}

	items := loaded.Items()

	if items.IsNil() || (items.Len() == 0) {

		first, ok := loadSameHost(actor, loaded.First())

		if !ok {
			return nil
		}

		items = first.Items()
	}

	result := make([]streams.Document, 0, limit)

	for item := range items.Range() {
		result = append(result, item)
		if len(result) == limit {
			break
		}
	}

	return result
}

// loadSameHost returns an embedded object as it is, and loads one named by URL only when the URL is on the
// actor's own host.  It returns FALSE for anything else, and for a load that fails.
func loadSameHost(actor streams.Document, value streams.Document) (streams.Document, bool) {

	if value.IsMap() {
		return value, true
	}

	if !value.IsString() {
		return streams.NilDocument(), false
	}

	// Get("id") on a string returns the string itself, with no request
	if uri.NotSameHost(value.ID(), actor.ID()) {
		return streams.NilDocument(), false
	}

	loaded, err := value.Load()

	if (err != nil) || !loaded.IsMap() {
		return streams.NilDocument(), false
	}

	return loaded, true
}

// LoadByActorID loads the stored profile of one remote actor.  It returns a NotFound error when the actor has
// never been read.
func (service *RemoteProfile) LoadByActorID(session data.Session, actorID string, profile *model.RemoteProfile) error {

	if err := service.collection(session).Load(notDeleted(exp.Equal("actorId", actorID)), profile); err != nil {
		return derp.Wrap(err, "service.RemoteProfile.LoadByActorID", "Loading RemoteProfile", actorID)
	}

	return nil
}

// QueryByActorIDs returns the stored profiles of the provided remote actors.  Actors never read are missing
// from the result.  Options may narrow the fields read, for a caller that needs only a few.
func (service *RemoteProfile) QueryByActorIDs(session data.Session, actorIDs []string, options ...option.Option) ([]model.RemoteProfile, error) {

	result := make([]model.RemoteProfile, 0, len(actorIDs))

	if len(actorIDs) == 0 {
		return result, nil
	}

	if err := service.collection(session).Query(&result, notDeleted(exp.In("actorId", actorIDs)), options...); err != nil {
		return nil, derp.Wrap(err, "service.RemoteProfile.QueryByActorIDs", "Querying RemoteProfiles")
	}

	return result, nil
}

// QueryRecommendableByTags returns the accounts that feature any of the provided hashtags (as stored: see
// interestTags) and that are recommendable on the provided day, most recently active first, at most maxRows of
// them.  idx_RemoteProfile_FeaturedTags serves the filter.  Every reader must pass the real time, because
// activity is judged on the day of the query.
func (service *RemoteProfile) QueryRecommendableByTags(session data.Session, tags []string, now time.Time, maxRows int) ([]model.RemoteProfile, error) {

	result := make([]model.RemoteProfile, 0)

	if len(tags) == 0 {
		return result, nil
	}

	criteria := exp.In("featuredTags", tags).And(recommendableCriteria(now))

	if err := service.collection(session).Query(&result, notDeleted(criteria), option.SortDesc("activeUntil"), option.MaxRows(int64(maxRows))); err != nil {
		return nil, derp.Wrap(err, "service.RemoteProfile.QueryRecommendableByTags", "Querying RemoteProfiles")
	}

	return result, nil
}

// remoteProfilePopularMaxAge is how long FediDB's listing of an account as popular counts.  Discovery reads
// FediDB once a day (consumer.ScheduleDaily), and each read that lists an account again moves its entry's
// date forward, so three days survives two failed runs, while an account FediDB stopped listing drops out of
// most_followed within three days rather than staying in it for good.
const remoteProfilePopularMaxAge = 3 * 24 * time.Hour

// QueryPopular returns the accounts that FediDB lists among its popular accounts and that are recommendable on
// the provided day, at most maxRows of them.  It reads only the FediDB source's own entry, which records that
// FediDB listed the account as popular (DiscoveryReasonPopular) within remoteProfilePopularMaxAge; its rank
// is FediDB's own ordering.  idx_RemoteProfile_FediDBPopular serves the filter and the sort.
func (service *RemoteProfile) QueryPopular(session data.Session, now time.Time, maxRows int) ([]model.RemoteProfile, error) {

	result := make([]model.RemoteProfile, 0)
	sourceField := "sources." + model.RemoteProfileSourceKey(model.DiscoverySourceFediDB)

	criteria := exp.Equal(sourceField+".reason", DiscoveryReasonPopular).
		AndGreaterOrEqual(sourceField+".date", now.Add(-remoteProfilePopularMaxAge).Unix()).
		And(recommendableCriteria(now))

	if err := service.collection(session).Query(&result, notDeleted(criteria), option.SortAsc(sourceField+".rank"), option.MaxRows(int64(maxRows))); err != nil {
		return nil, derp.Wrap(err, "service.RemoteProfile.QueryPopular", "Querying RemoteProfiles")
	}

	return result, nil
}

// remoteProfilePopularRank returns the account's rank among FediDB's popular accounts (1 is first), or 0 when FediDB
// did not list it as popular or gave no rank
func remoteProfilePopularRank(profile model.RemoteProfile) int {

	source, exists := profile.Sources[model.RemoteProfileSourceKey(model.DiscoverySourceFediDB)]

	if !exists || (source.Reason != DiscoveryReasonPopular) {
		return 0
	}

	return max(source.Rank, 0)
}

// remoteProfilePinnedCount returns how many posts the account pins (Mastodon's featured collection)
func remoteProfilePinnedCount(profile model.RemoteProfile) int {
	return len(profile.PinnedIDs)
}

// remoteProfileDirectoryCount returns how many directories and discovery lists other than FediDB's listed the
// account within remoteProfilePopularMaxAge of `now`: a Mastodon directory ("directory:<host>"), Owncast, and
// the rest of model.DiscoverySourceNames.  Entries Qwerty writes for its own reasons (a read queued because a
// friend follows the account, a Recommends list) are not listings, so only a named discovery source counts.
// Being listed is never consent: this only ranks an account that HasConsent already allows.
func remoteProfileDirectoryCount(profile model.RemoteProfile, now time.Time) int {

	oldest := now.Add(-remoteProfilePopularMaxAge).Unix()
	seen := make(map[string]bool, len(profile.Sources))

	for _, source := range profile.Sources {

		if (source.Date < oldest) || !isDirectorySource(source.Name) {
			continue
		}

		seen[source.Name] = true
	}

	return len(seen)
}

// isDirectorySource returns TRUE for the name of a discovery source that lists accounts, other than FediDB
func isDirectorySource(name string) bool {

	if name == model.DiscoverySourceFediDB {
		return false
	}

	if strings.HasPrefix(name, model.DiscoverySourceDirectory+":") {
		return len(name) > len(model.DiscoverySourceDirectory)+1
	}

	return slices.Contains(model.DiscoverySourceNames(), name) && (name != model.DiscoverySourceDirectory)
}

// recommendableCriteria is model.RemoteProfile.IsRecommendableAt(now) as a database filter.  Change both together.
// A consent flag the actor did not publish is absent from the record, and {$ne: false} matches an absent
// field, so only a published FALSE refuses.  isRobotsRefused is written only when TRUE, so {$ne: true} also
// matches a profile stored before it existed.  Every other field is written on every save.
func recommendableCriteria(now time.Time) exp.Expression {
	return exp.NotEqual("discoverable", false).
		AndNotEqual("indexable", false).
		AndNotEqual("canFeature", false).
		AndNotEqual("searchable", false).
		AndNotEqual("isRobotsRefused", true).
		AndEqual("isBot", false).
		AndEqual("isSuspended", false).
		AndEqual("isMemorial", false).
		AndEqual("movedTo", "").
		AndEqual("isOptedOut", false).
		AndEqual("isUnavailable", false).
		AndGreaterOrEqual("activeUntil", now.Unix())
}
