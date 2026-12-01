package service

import (
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
)

// RemoteProfile keeps what Qwerty knows about accounts on other servers that it might recommend
type RemoteProfile struct {
	activityService *ActivityStream
	hostname        string
	queue           *queue.Queue
}

// NewRemoteProfile returns a fully initialized RemoteProfile service
func NewRemoteProfile() RemoteProfile {
	return RemoteProfile{}
}

// Refresh updates any stateful data that is cached inside this service.
func (service *RemoteProfile) Refresh(factory *Factory) {
	service.activityService = factory.ActivityStream()
	service.hostname = factory.Hostname()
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

// Queue asks for an actor's profile to be read and saved, with the source that suggested it.  One task per
// actor: a source that lists an account already waiting adds nothing but its own task's signature collision.
func (service *RemoteProfile) Queue(session data.Session, actorID string, source model.RemoteProfileSource) {

	if (actorID == "") || (service.queue == nil) {
		return
	}

	task := queue.NewTask("RefreshRemoteProfile", mapof.Any{
		"hostname": service.hostname,
		"actorId":  actorID,
		"source":   source.Name,
		"reason":   source.Reason,
		"rank":     source.Rank,
	}, queue.WithSignature("RefreshRemoteProfile:"+service.hostname+":"+actorID+":"+source.Name))

	if err := service.queue.Publish(task); err != nil {
		derp.Report(derp.Wrap(err, "service.RemoteProfile.Queue", "Queueing refresh", actorID))
	}
}

// RefreshFromActor reads an actor, its featured hashtags, and its pinned posts, and saves what they say.  The
// actor's own document is the only authority on consent: a directory that lists an account is never read for
// discoverable or indexable.  Every read goes through the application client and its SSRF policy.
func (service *RemoteProfile) RefreshFromActor(session data.Session, actor streams.Document, source *model.RemoteProfileSource) (model.RemoteProfile, error) {

	const location = "service.RemoteProfile.RefreshFromActor"

	profile := model.NewRemoteProfile()
	profile.ApplyActor(actor)
	profile.FetchedDate = time.Now().Unix()

	if profile.ActorID == "" {
		return profile, derp.BadRequest(location, "Actor has no id")
	}

	// RULE: Signals are read only from an account that may be recommended.  Anything else is saved with its
	// refusal recorded, so it is never fetched for content, and never shown.
	if profile.IsRecommendable() {
		profile.FeaturedTags = readFeaturedTags(actor)
		profile.PinnedIDs = readPinnedIDs(actor)
	}

	if err := queries.UpsertRemoteProfile(session.Context(), service.collection(session), &profile, source, time.Now().UnixMilli()); err != nil {
		return profile, derp.Wrap(err, location, "Saving RemoteProfile", profile.ActorID)
	}

	return profile, nil
}

// readFeaturedTags reads an actor's featuredTags collection (Mastodon), at most ten names, normalized.  Like
// Mastodon, it keeps only Hashtag items and ignores their links.  An actor without the collection falls back to
// the Hashtags in its featured collection, as Mastodon does.
func readFeaturedTags(actor streams.Document) []string {

	result := make([]string, 0, remoteProfileMaxFeaturedTags)
	seen := make(map[string]bool)

	collection := actor.Get("featuredTags")

	if collection.IsNil() {
		collection = actor.Get("featured")
	}

	items := loadCollectionItems(collection, remoteProfileMaxFeaturedTags*3)

	for _, item := range items {

		if item.Type() != "Hashtag" {
			continue
		}

		tag := model.ToToken(item.Name())

		// RULE: An opt-out marker is never an interest
		if (tag == "") || seen[tag] || model.IsOptOutMarker(tag) {
			continue
		}

		seen[tag] = true
		result = append(result, tag)

		if len(result) == remoteProfileMaxFeaturedTags {
			break
		}
	}

	return result
}

// readPinnedIDs reads the IDs of an actor's pinned posts (Mastodon's featured collection), at most five, and
// only those on the actor's own server, as Mastodon accepts them
func readPinnedIDs(actor streams.Document) []string {

	result := make([]string, 0, remoteProfileMaxPins)

	for _, item := range loadCollectionItems(actor.Get("featured"), remoteProfileMaxPins*3) {

		if item.Type() == "Hashtag" {
			continue
		}

		if id := item.ID(); (id != "") && item.IsSameOrigin(actor.ID()) {
			result = append(result, id)
		}

		if len(result) == remoteProfileMaxPins {
			break
		}
	}

	return result
}

// loadCollectionItems loads a collection (or its first page) and returns at most `limit` of its items,
// without fetching the items themselves
func loadCollectionItems(collection streams.Document, limit int) []streams.Document {

	if collection.IsNil() {
		return nil
	}

	// An embedded collection is used as delivered; only a link is fetched
	loaded := collection

	if !collection.IsMap() {

		fetched, err := collection.Load()

		if err != nil {
			return nil
		}

		loaded = fetched
	}

	items := loaded.Items()

	if (items.IsNil() || (items.Len() == 0)) && loaded.First().NotNil() {

		first := loaded.First()

		if !first.IsMap() {
			if fetched, err := first.Load(); err == nil {
				first = fetched
			}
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
func recommendableCriteria() exp.Expression {
	return exp.Equal("discoverable", true).
		AndEqual("indexable", true).
		AndEqual("isBot", false).
		AndEqual("isSuspended", false).
		AndEqual("isMemorial", false).
		AndEqual("movedTo", "").
		AndEqual("isOptedOut", false)
}
