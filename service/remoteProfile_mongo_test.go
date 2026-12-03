package service

import (
	"context"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/asnormalizer"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/mongo"
)

// remoteProfileClient serves scripted documents by URL and records every URL it is asked to load
type remoteProfileClient struct {
	documents map[string]any
	mutex     sync.Mutex
	loaded    []string
}

func (client *remoteProfileClient) SetRootClient(streams.Client) {}

func (client *remoteProfileClient) Save(streams.Document) error { return nil }

func (client *remoteProfileClient) Delete(string) error { return nil }

func (client *remoteProfileClient) Load(url string, _ ...any) (streams.Document, error) {

	client.mutex.Lock()
	client.loaded = append(client.loaded, url)
	client.mutex.Unlock()

	if document, exists := client.documents[url]; exists {
		return streams.NewDocument(document, streams.WithClient(client)), nil
	}

	return streams.NilDocument(), derp.NotFound("remoteProfileClient.Load", "Not scripted", url)
}

// remoteActor returns an actor with its featured hashtags and pins embedded, so nothing is fetched
func remoteActor(id string, summary string, discoverable bool) streams.Document {
	return streams.NewDocument(mapof.Any{
		"id":                id,
		"type":              "Person",
		"name":              "Remote Writer",
		"preferredUsername": "writer",
		"summary":           summary,
		"discoverable":      discoverable,
		"indexable":         true,
		"icon":              mapof.Any{"type": "Image", "url": id + "/avatar.png"},
		"featuredTags": mapof.Any{
			"type": "Collection",
			"items": []any{
				mapof.Any{"type": "Hashtag", "name": "#Books"},
				mapof.Any{"type": "Hashtag", "name": "#poetry"},
			},
		},
		"featured": mapof.Any{
			"type": "OrderedCollection",
			"orderedItems": []any{
				mapof.Any{"id": id + "/statuses/1", "type": "Note"},
				mapof.Any{"id": "https://elsewhere.social/statuses/2", "type": "Note"}, // not the actor's own server
			},
		},
		"outbox": activeOutbox(time.Now()),
	})
}

// activeOutbox is an embedded outbox holding two posts from the past week, which is active enough to be
// recommended (model.RemoteProfileMinPosts)
func activeOutbox(now time.Time) mapof.Any {
	return mapof.Any{
		"type": "OrderedCollection",
		"orderedItems": []any{
			mapof.Any{"type": "Create", "published": now.Add(-24 * time.Hour).Format(time.RFC3339)},
			mapof.Any{"type": "Create", "published": now.Add(-7 * 24 * time.Hour).Format(time.RFC3339)},
		},
	}
}

// newRemoteProfileTest returns a RemoteProfile service, a plain session, and the database
func newRemoteProfileTest(t *testing.T) (*RemoteProfile, data.Session, *mongo.Database) {
	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.RemoteProfile(context.Background(), database))
	return &RemoteProfile{}, newStreamTokenSession(t, database), database
}

// loadStoredProfile reads a profile back from the database, as stored
func loadStoredProfile(t *testing.T, database *mongo.Database, actorID string) model.RemoteProfile {
	stored := model.NewRemoteProfile()
	require.NoError(t, database.Collection("RemoteProfile").FindOne(context.Background(), bson.M{"actorId": actorID}).Decode(&stored))
	return stored
}

// TestRemoteProfile_RefreshAndRecommend saves each actor's consent and signals, and recommends only those
// that may be recommended
func TestRemoteProfile_RefreshAndRecommend(t *testing.T) {

	service, session, database := newRemoteProfileTest(t)

	writer := "https://remote.social/users/writer"
	shy := "https://remote.social/users/shy"
	refuser := "https://remote.social/users/refuser"

	profile, err := service.RefreshFromActor(session, remoteActor(writer, "Poems and essays.", true), &model.RemoteProfileSource{Name: "fedidb", Reason: "popular", Date: 1})
	require.NoError(t, err)
	require.Equal(t, []string{"books", "poetry"}, profile.FeaturedTags)
	require.Equal(t, []string{writer + "/statuses/1"}, profile.PinnedIDs)
	require.Equal(t, "@writer@remote.social", profile.Handle)

	_, err = service.RefreshFromActor(session, remoteActor(shy, "Poems.", false), nil)
	require.NoError(t, err)

	_, err = service.RefreshFromActor(session, remoteActor(refuser, "Poems. #NoLLMs", true), nil)
	require.NoError(t, err)

	found, err := service.QueryRecommendableByTags(session, []string{"poetry"}, time.Now(), 10)
	require.NoError(t, err)
	require.Len(t, found, 1, "only the account that did not refuse")
	require.Equal(t, writer, found[0].ActorID)

	// A refusing account is stored with its decisions alone: nothing that shows or describes it
	for _, actorID := range []string{refuser, shy} {
		stored := loadStoredProfile(t, database, actorID)
		require.Empty(t, stored.Name, actorID)
		require.Empty(t, stored.Handle, actorID)
		require.Empty(t, stored.IconURL, actorID)
		require.Empty(t, stored.FeaturedTags, actorID)
		require.Empty(t, stored.PinnedIDs, actorID)
	}

	stored := loadStoredProfile(t, database, refuser)
	require.True(t, stored.IsOptedOut)
	require.Equal(t, []string{"nollms"}, stored.OptOutMarkers)
	require.Equal(t, false, *loadStoredProfile(t, database, shy).Discoverable)

	// A second source, whose name holds a dot, keeps the first: one profile, both sources
	_, err = service.RefreshFromActor(session, remoteActor(writer, "Poems and essays.", true), &model.RemoteProfileSource{Name: "directory:mastodon.social", Reason: "writer", Date: 2})
	require.NoError(t, err)

	count, err := database.Collection("RemoteProfile").CountDocuments(context.Background(), bson.M{"actorId": writer})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	stored = loadStoredProfile(t, database, writer)
	require.Len(t, stored.Sources, 2)
	require.Equal(t, "popular", stored.Sources["fedidb"].Reason)
	require.Equal(t, "writer", stored.Sources[model.RemoteProfileSourceKey("directory:mastodon.social")].Reason)
	require.Equal(t, "directory:mastodon.social", stored.Sources[model.RemoteProfileSourceKey("directory:mastodon.social")].Name)

	// The account later opts out: it drops from recommendations at once
	_, err = service.RefreshFromActor(session, remoteActor(writer, "Poems. NoBot", true), nil)
	require.NoError(t, err)

	found, err = service.QueryRecommendableByTags(session, []string{"poetry"}, time.Now(), 10)
	require.NoError(t, err)
	require.Empty(t, found)
}

// TestRemoteProfile_CriteriaMatchIsRecommendable holds the database filter to the model's rule, for every
// state of the two consent flags and every refusal
func TestRemoteProfile_CriteriaMatchIsRecommendable(t *testing.T) {

	service, session, database := newRemoteProfileTest(t)

	variants := map[string]func(mapof.Any){
		"both true":              func(mapof.Any) {},
		"both absent":            func(a mapof.Any) { delete(a, "discoverable"); delete(a, "indexable") },
		"discoverable absent":    func(a mapof.Any) { delete(a, "discoverable") },
		"indexable absent":       func(a mapof.Any) { delete(a, "indexable") },
		"discoverable false":     func(a mapof.Any) { a["discoverable"] = false },
		"indexable false":        func(a mapof.Any) { a["indexable"] = false },
		"absent and false":       func(a mapof.Any) { delete(a, "discoverable"); a["indexable"] = false },
		"absent with a marker":   func(a mapof.Any) { delete(a, "discoverable"); delete(a, "indexable"); a["summary"] = "noindex" },
		"bot":                    func(a mapof.Any) { a["type"] = "Service" },
		"suspended":              func(a mapof.Any) { a["suspended"] = true },
		"memorial":               func(a mapof.Any) { a["memorial"] = true },
		"moved":                  func(a mapof.Any) { a["movedTo"] = "https://elsewhere.social/users/x" },
		"marker in a summaryMap": func(a mapof.Any) { a["summaryMap"] = mapof.Any{"en": "&#35;NoAI"} },
		"public may feature": func(a mapof.Any) {
			a["interactionPolicy"] = mapof.Any{"canFeature": mapof.Any{"automaticApproval": "https://www.w3.org/ns/activitystreams#Public"}}
		},
		"followers may feature": func(a mapof.Any) {
			a["interactionPolicy"] = mapof.Any{"canFeature": mapof.Any{"automaticApproval": []any{"https://remote.social/users/x/followers"}}}
		},
		"quiet for 46 days":      func(a mapof.Any) { a["outbox"] = activeOutbox(time.Now().Add(-46 * 24 * time.Hour)) },
		"searchable by anyone":   func(a mapof.Any) { a["searchableBy"] = []any{"https://www.w3.org/ns/activitystreams#Public"} },
		"searchable by itself":   func(a mapof.Any) { a["searchableBy"] = []any{a["id"]} },
		"robots noai":            func(a mapof.Any) { a["xRobotsTag"] = "noai, noimageai" },
		"robots noindex":         func(a mapof.Any) { a["xRobotsTag"] = "noindex" },
		"robots none":            func(a mapof.Any) { a["xRobotsTag"] = "none" },
		"robots noimageai alone": func(a mapof.Any) { a["xRobotsTag"] = "noimageai" },
		"SPC alone":              func(a mapof.Any) { a["SPC"] = 1 },
		"one post": func(a mapof.Any) {
			a["outbox"] = mapof.Any{"type": "OrderedCollection", "orderedItems": []any{mapof.Any{"type": "Create", "published": time.Now().Format(time.RFC3339)}}}
		},
	}

	expected := make(map[string]bool)

	for name, change := range variants {

		actor := remoteActor("https://remote.social/users/"+name, "Poems.", true).Map()
		actor["id"] = "https://remote.social/users/" + name
		change(actor)

		profile, err := service.RefreshFromActor(session, streams.NewDocument(actor), nil)
		require.NoError(t, err, name)

		if profile.IsRecommendable() {
			expected[profile.ActorID] = true
		}
	}

	require.Len(t, expected, 8, "both true, both absent, each one absent, the public allowed to feature, searchable by anyone, image training refused alone, and SPC alone")

	// RULE: The criteria are queried alone.  A refusing profile is stored with no featured hashtags (Redact),
	// so a query by hashtag would pass even if a criterion were missing.
	found := make([]model.RemoteProfile, 0)
	require.NoError(t, service.collection(session).Query(&found, notDeleted(recommendableCriteria(time.Now()))))

	actual := make(map[string]bool)
	for _, profile := range found {
		actual[profile.ActorID] = true
	}

	require.Equal(t, expected, actual)

	// And the refusal is stored, not only decided in memory
	stored := loadStoredProfile(t, database, "https://remote.social/users/followers may feature")
	require.NotNil(t, stored.CanFeature)
	require.False(t, *stored.CanFeature)
	require.False(t, stored.IsRecommendable(), "a profile read back refuses as it did when it was fetched")

	// Activity is stored as the day the account stops counting as active, so it is judged on the day of
	// the recommendation, not the day of the fetch
	active := loadStoredProfile(t, database, "https://remote.social/users/both true")
	require.True(t, active.IsRecommendableAt(time.Now()))
	require.False(t, active.IsRecommendableAt(time.Now().Add(45*24*time.Hour)), "the newer post is a day old and the older a week, so 45 days on it has gone quiet")

	found = make([]model.RemoteProfile, 0)
	require.NoError(t, service.collection(session).Query(&found, notDeleted(recommendableCriteria(time.Now().Add(45*24*time.Hour)))))
	require.Empty(t, found, "and the query agrees")
}

// TestRemoteProfile_FeaturedTagMarkerOptsOut refuses an account that features an opt-out hashtag
func TestRemoteProfile_FeaturedTagMarkerOptsOut(t *testing.T) {

	service, session, database := newRemoteProfileTest(t)

	actorID := "https://remote.social/users/tagged"
	actor := remoteActor(actorID, "Poems.", true).Map()
	actor["featuredTags"] = mapof.Any{
		"type": "Collection",
		"items": []any{
			mapof.Any{"type": "Hashtag", "name": "#poetry"},
			mapof.Any{"type": "Hashtag", "name": "#NoAI"},
		},
	}

	profile, err := service.RefreshFromActor(session, streams.NewDocument(actor), nil)
	require.NoError(t, err)
	require.False(t, profile.IsRecommendable())

	stored := loadStoredProfile(t, database, actorID)
	require.Equal(t, []string{"noai"}, stored.OptOutMarkers)
	require.True(t, stored.IsOptedOut)
	require.Empty(t, stored.FeaturedTags, "a refusing account keeps no signals")
	require.Empty(t, stored.Name)
}

// TestRemoteProfile_FlagsSurviveTheNormalizer loads an actor the way RefreshRemoteProfile does, through
// asnormalizer.Actor, so a flag the client stack drops can never reach the profile.  Until 2026-12-01 the
// normalizer dropped indexable, suspended, memorial, featuredTags, and any discoverable that was FALSE.
func TestRemoteProfile_FlagsSurviveTheNormalizer(t *testing.T) {

	service, session, database := newRemoteProfileTest(t)

	actorID := "https://remote.social/users/normalized"
	tagsURL := actorID + "/collections/tags"

	client := &remoteProfileClient{documents: map[string]any{
		tagsURL: map[string]any{
			"id":    tagsURL,
			"type":  "Collection",
			"items": []any{map[string]any{"type": "Hashtag", "name": "#Books"}},
		},
	}}

	normalize := func(raw map[string]any) streams.Document {
		return streams.NewDocument(asnormalizer.Actor(streams.NewDocument(raw)), streams.WithClient(client))
	}

	raw := map[string]any{
		"id":                actorID,
		"type":              "Person",
		"preferredUsername": "normalized",
		"discoverable":      true,
		"indexable":         true,
		"accountType":       "WRITER",
		"featuredTags":      tagsURL,
		"outbox":            activeOutbox(time.Now()),
		"interactionPolicy": map[string]any{"canFeature": map[string]any{"automaticApproval": []any{"https://www.w3.org/ns/activitystreams#Public"}}},
	}

	profile, err := service.RefreshFromActor(session, normalize(raw), nil)
	require.NoError(t, err)
	require.True(t, profile.IsRecommendable())
	require.Equal(t, true, *profile.CanFeature, "interactionPolicy.canFeature survives the normalizer")
	require.Equal(t, []string{"books"}, profile.FeaturedTags, "featuredTags survives the normalizer")
	require.Equal(t, "WRITER", profile.AccountType)
	require.Equal(t, true, *profile.Indexable)

	// Each refusal survives too
	refusals := map[string]func(map[string]any){
		"discoverable false": func(a map[string]any) { a["discoverable"] = false },
		"indexable false":    func(a map[string]any) { a["indexable"] = false },
		"suspended":          func(a map[string]any) { a["suspended"] = true },
		"memorial":           func(a map[string]any) { a["memorial"] = true },
		"followers may feature": func(a map[string]any) {
			a["interactionPolicy"] = map[string]any{"canFeature": map[string]any{"automaticApproval": []any{actorID + "/followers"}}}
		},
		"marker in summaryMap": func(a map[string]any) {
			a["summaryMap"] = map[string]any{"en": "Poems. #NoBot"}
		},
	}

	for name, change := range refusals {
		actor := maps.Clone(raw)
		change(actor)
		profile, err := service.RefreshFromActor(session, normalize(actor), nil)
		require.NoError(t, err, name)
		require.False(t, profile.IsRecommendable(), name)
	}

	// A software that publishes neither flag is not held to them
	delete(raw, "discoverable")
	delete(raw, "indexable")

	profile, err = service.RefreshFromActor(session, normalize(raw), nil)
	require.NoError(t, err)
	require.Nil(t, profile.Discoverable)
	require.Nil(t, profile.Indexable)
	require.True(t, profile.IsRecommendable())

	stored := loadStoredProfile(t, database, actorID)
	require.Nil(t, stored.Discoverable, "an absent flag is not stored, not even from an earlier fetch")
	require.Nil(t, stored.Indexable)
}

// TestRemoteProfile_CollectionsFetchOnlyFromTheActorsHost reads collections and their first pages only from
// the actor's own host, and never loads a bare-URL item
func TestRemoteProfile_CollectionsFetchOnlyFromTheActorsHost(t *testing.T) {

	service, session, _ := newRemoteProfileTest(t)

	actorID := "https://remote.social/users/links"
	featuredURL := actorID + "/collections/featured"
	pageURL := featuredURL + "?page=1"

	client := &remoteProfileClient{documents: map[string]any{
		featuredURL: map[string]any{"id": featuredURL, "type": "OrderedCollection", "first": pageURL},
		pageURL: map[string]any{
			"id":   pageURL,
			"type": "OrderedCollectionPage",
			"orderedItems": []any{
				actorID + "/statuses/1",               // a pin by link: taken as its id
				"https://elsewhere.social/statuses/2", // not the actor's server: dropped
				map[string]any{"id": actorID + "/statuses/3", "type": "Note"},
			},
		},
	}}

	actor := streams.NewDocument(map[string]any{
		"id":           actorID,
		"type":         "Person",
		"featuredTags": "https://evil.com/tags", // another host: never fetched
		"featured":     featuredURL,
		"outbox":       activeOutbox(time.Now()),
	}, streams.WithClient(client))

	profile, err := service.RefreshFromActor(session, actor, nil)
	require.NoError(t, err)
	require.Equal(t, []string{actorID + "/statuses/1", actorID + "/statuses/3"}, profile.PinnedIDs)

	// featuredTags is on another host, so it is refused, and the featured collection is not its fallback
	require.Empty(t, profile.FeaturedTags)
	require.False(t, slices.Contains(client.loaded, "https://evil.com/tags"))

	// Only the collection and its first page were loaded: no item, on any host
	for _, url := range client.loaded {
		require.Contains(t, []string{featuredURL, pageURL}, url)
	}

	// A first page on another host is refused too
	client.documents[featuredURL] = map[string]any{"id": featuredURL, "type": "OrderedCollection", "first": "https://evil.com/page"}
	client.loaded = nil

	profile, err = service.RefreshFromActor(session, actor, nil)
	require.NoError(t, err)
	require.Empty(t, profile.PinnedIDs)
	require.NotContains(t, client.loaded, "https://evil.com/page")

	// Featured-tag items given as links are never loaded either
	client.documents[featuredURL] = map[string]any{"id": featuredURL, "type": "Collection", "items": []any{"https://remote.social/tags/books"}}
	client.loaded = nil

	actor = streams.NewDocument(map[string]any{"id": actorID, "type": "Person", "featured": featuredURL}, streams.WithClient(client))
	profile, err = service.RefreshFromActor(session, actor, nil)
	require.NoError(t, err)
	require.Empty(t, profile.FeaturedTags)
	require.NotContains(t, client.loaded, "https://remote.social/tags/books")
}

// TestRemoteProfile_OlderFetchNeverOverwritesANewerOne lets a fetch that finishes late, on another server,
// record its source and nothing else
func TestRemoteProfile_OlderFetchNeverOverwritesANewerOne(t *testing.T) {

	service, session, database := newRemoteProfileTest(t)
	collection := service.collection(session)

	actorID := "https://remote.social/users/raced"

	newer := model.NewRemoteProfile()
	newer.ActorID = actorID
	newer.Name = "Newer"
	newer.FetchedDate = 2000
	require.NoError(t, queries.UpsertRemoteProfile(context.Background(), collection, &newer, &model.RemoteProfileSource{Name: "fedidb", Reason: "popular"}, 1))

	older := model.NewRemoteProfile()
	older.ActorID = actorID
	older.Name = "Older"
	older.FetchedDate = 1000
	require.NoError(t, queries.UpsertRemoteProfile(context.Background(), collection, &older, &model.RemoteProfileSource{Name: "owncast", Reason: "streamer"}, 2))

	count, err := database.Collection("RemoteProfile").CountDocuments(context.Background(), bson.M{"actorId": actorID})
	require.NoError(t, err)
	require.Equal(t, int64(1), count, "the stale fetch created no duplicate")

	stored := loadStoredProfile(t, database, actorID)
	require.Equal(t, "Newer", stored.Name)
	require.Equal(t, int64(2000), stored.FetchedDate)
	require.Len(t, stored.Sources, 2, "the stale fetch still recorded its source")

	// A fetch in the same second, or later, applies
	same := model.NewRemoteProfile()
	same.ActorID = actorID
	same.Name = "Same"
	same.FetchedDate = 2000
	require.NoError(t, queries.UpsertRemoteProfile(context.Background(), collection, &same, nil, 3))
	require.Equal(t, "Same", loadStoredProfile(t, database, actorID).Name)

	// A refusal older than the stored fetch changes nothing
	require.NoError(t, queries.MarkRemoteProfileUnavailable(context.Background(), collection, actorID, 404, 1500, 4))
	require.False(t, loadStoredProfile(t, database, actorID).IsUnavailable)
}

// TestRemoteProfile_UnavailableStopsRecommending withdraws an account whose server now answers 404, 410,
// 401, or 403, and a later successful read restores it
func TestRemoteProfile_UnavailableStopsRecommending(t *testing.T) {

	service, session, database := newRemoteProfileTest(t)

	actorID := "https://remote.social/users/gone"

	_, err := service.RefreshFromActor(session, remoteActor(actorID, "Poems.", true), nil)
	require.NoError(t, err)

	found, err := service.QueryRecommendableByTags(session, []string{"poetry"}, time.Now(), 10)
	require.NoError(t, err)
	require.Len(t, found, 1)

	require.NoError(t, service.MarkUnavailable(session, actorID, 410))

	found, err = service.QueryRecommendableByTags(session, []string{"poetry"}, time.Now(), 10)
	require.NoError(t, err)
	require.Empty(t, found)

	stored := loadStoredProfile(t, database, actorID)
	require.True(t, stored.IsUnavailable)
	require.Equal(t, 410, stored.UnavailableCode)
	require.Empty(t, stored.Name)
	require.Empty(t, stored.FeaturedTags)
	require.False(t, stored.IsRecommendable())

	// An account never stored is not created by a refusal
	require.NoError(t, service.MarkUnavailable(session, "https://remote.social/users/never", 404))
	count, err := database.Collection("RemoteProfile").CountDocuments(context.Background(), bson.M{"actorId": "https://remote.social/users/never"})
	require.NoError(t, err)
	require.Zero(t, count)

	// The account answers again
	_, err = service.RefreshFromActor(session, remoteActor(actorID, "Poems.", true), nil)
	require.NoError(t, err)

	stored = loadStoredProfile(t, database, actorID)
	require.False(t, stored.IsUnavailable)
	require.Zero(t, stored.UnavailableCode)
	require.True(t, stored.IsRecommendable())
}
