package service

import (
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

	// RULE: Signals are read and kept only for an account that may be recommended.  Anything else is saved
	// with its decisions alone (see Redact), so nothing that shows or describes it is stored.
	if profile.IsRecommendable() {
		profile.FeaturedTags = interestTags(tagNames)
		profile.PinnedIDs = readPinnedIDs(actor)
	} else {
		profile.Redact()
	}

	if err := queries.UpsertRemoteProfile(session.Context(), service.collection(session), &profile, source, time.Now().UnixMilli()); err != nil {
		return profile, derp.Wrap(err, location, "Saving RemoteProfile", profile.ActorID)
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

	return nil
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

// QueryRecommendableByTags returns recommendable accounts that feature any of the provided hashtags
func (service *RemoteProfile) QueryRecommendableByTags(session data.Session, tags []string, maxRows int) ([]model.RemoteProfile, error) {

	result := make([]model.RemoteProfile, 0)

	criteria := exp.In("featuredTags", tags).And(recommendableCriteria())

	if err := service.collection(session).Query(&result, notDeleted(criteria), option.MaxRows(int64(maxRows))); err != nil {
		return nil, derp.Wrap(err, "service.RemoteProfile.QueryRecommendableByTags", "Querying RemoteProfiles")
	}

	return result, nil
}

// recommendableCriteria is model.RemoteProfile.IsRecommendable as a database filter.  Change both together.
// A consent flag the actor did not publish is absent from the record, and {$ne: false} matches an absent
// field, so only a published FALSE refuses.  Every other field is written on every save.
func recommendableCriteria() exp.Expression {
	return exp.NotEqual("discoverable", false).
		AndNotEqual("indexable", false).
		AndNotEqual("canFeature", false).
		AndEqual("isBot", false).
		AndEqual("isSuspended", false).
		AndEqual("isMemorial", false).
		AndEqual("movedTo", "").
		AndEqual("isOptedOut", false).
		AndEqual("isUnavailable", false)
}
