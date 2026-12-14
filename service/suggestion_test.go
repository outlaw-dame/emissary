package service

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestSuggestionMerger merges every reason for one account into one candidate, in the order first found, and
// leaves out an account that gathered no reason
func TestSuggestionMerger(t *testing.T) {

	publication := primitive.NewObjectID()
	merger := newSuggestionMerger()

	merger.get("https://remote.example/users/a").AddSource(model.SuggestionSourceFriendsOfFriends)
	merger.get("https://remote.example/users/b").AddSource(model.SuggestionSourceMostFollowed)
	merger.get("https://remote.example/users/a").AddSource(model.SuggestionSourceFeatured)
	merger.get("https://remote.example/users/a").AddRecommendedBy(publication)
	merger.get("https://remote.example/users/c") // named, but given no reason
	merger.get("https://remote.example/users/b").AddSource(model.SuggestionSourceMostFollowed)

	list := merger.list()
	require.Len(t, list, 2)

	require.Equal(t, "https://remote.example/users/a", list[0].ActorID)
	require.Equal(t, []string{model.SuggestionSourceFeatured, model.SuggestionSourceFriendsOfFriends}, list[0].Sources, "sources in Mastodon's fixed order")
	require.Equal(t, []primitive.ObjectID{publication}, list[0].RecommendedBy)
	require.Equal(t, 0, list[0].Order)

	require.Equal(t, "https://remote.example/users/b", list[1].ActorID)
	require.Equal(t, []string{model.SuggestionSourceMostFollowed}, list[1].Sources)
	require.Equal(t, 1, list[1].Order)
}

// TestSuggestionMerger_PublicationOnly keeps an account that only publications recommend, with no standard source
func TestSuggestionMerger_PublicationOnly(t *testing.T) {

	merger := newSuggestionMerger()
	merger.get("https://remote.example/users/a").AddRecommendedBy(primitive.NewObjectID())

	list := merger.list()
	require.Len(t, list, 1)
	require.Equal(t, []string{}, list[0].Sources)
}

// TestCountFriendFollows counts different friends, not rows, and falls back to the human-facing URL
func TestCountFriendFollows(t *testing.T) {

	alice, bob := primitive.NewObjectID(), primitive.NewObjectID()

	rows := []model.Following{
		{UserID: alice, ProfileURL: "https://remote.example/users/x"},
		{UserID: alice, ProfileURL: "https://remote.example/users/x"}, // the same friend twice
		{UserID: bob, ProfileURL: "https://remote.example/users/x"},
		{UserID: bob, URL: "https://remote.example/@y"},
		{UserID: bob}, // names nobody
	}

	require.Equal(t, map[string]int{
		"https://remote.example/users/x": 2,
		"https://remote.example/@y":      1,
	}, countFriendFollows(rows))
}

// TestSuggestionPublications keeps only public publications other than the User, ordered by name
func TestSuggestionPublications(t *testing.T) {

	viewer := primitive.NewObjectID()

	user := func(name string, accountType string, isPublic bool) model.User {
		result := model.NewUser()
		result.DisplayName = name
		result.AccountType = accountType
		result.IsPublic = isPublic
		return result
	}

	self := user("Myself", model.AccountTypeWriter, true)
	self.UserID = viewer

	result := suggestionPublications([]model.User{
		user("Zebra Weekly", model.AccountTypeWriter, true),
		user("a person", model.AccountTypeStandard, true),
		user("The Slow Hour", model.AccountTypeJournalist, true),
		user("Private Paper", model.AccountTypeWriter, false),
		self,
		user("field notes", model.AccountTypeOrganization, true),
	}, viewer)

	names := make([]string, 0, len(result))
	for _, publication := range result {
		names = append(names, publication.DisplayName)
	}

	require.Equal(t, []string{"field notes", "The Slow Hour", "Zebra Weekly"}, names)
}

// TestIsSuggestableUser suggests a local User only when they are public, discoverable, accept recommendations,
// have not moved, and are not the viewer
func TestIsSuggestableUser(t *testing.T) {

	viewer := primitive.NewObjectID()

	good := model.NewUser()
	good.IsPublic = true
	good.IsDiscoverable = true
	require.True(t, isSuggestableUser(good, viewer))

	cases := map[string]func(*model.User){
		"private":          func(user *model.User) { user.IsPublic = false },
		"not discoverable": func(user *model.User) { user.IsDiscoverable = false },
		"no recommend":     func(user *model.User) { user.NoRecommend = true },
		"moved":            func(user *model.User) { user.MovedTo = "https://elsewhere.example/@me" },
		"deleted":          func(user *model.User) { user.DeleteDate = time.Now().Unix() },
		"the viewer":       func(user *model.User) { user.UserID = viewer },
	}

	for name, change := range cases {
		user := good
		change(&user)
		require.False(t, isSuggestableUser(user, viewer), name)
	}
}

// TestIsHandPicked separates the lists a person chose from machine suggestions
func TestIsHandPicked(t *testing.T) {
	require.True(t, isHandPicked(model.SuggestionCandidate{Sources: []string{model.SuggestionSourceFeatured}}))
	require.True(t, isHandPicked(model.SuggestionCandidate{RecommendedBy: []primitive.ObjectID{primitive.NewObjectID()}}))
	require.False(t, isHandPicked(model.SuggestionCandidate{Sources: []string{model.SuggestionSourceFriendsOfFriends}}))
	require.False(t, isHandPicked(model.SuggestionCandidate{Sources: []string{model.SuggestionSourceMostFollowed}}))
}

// TestSuggestion_IsLocal compares hosts without regard to case
func TestSuggestion_IsLocal(t *testing.T) {
	service := Suggestion{host: "https://local.example"}
	require.True(t, service.isLocal("https://LOCAL.example/@writer"))
	require.False(t, service.isLocal("https://remote.example/users/writer"))
	require.False(t, service.isLocal(""))

	dev := Suggestion{host: "http://localhost:8080"}
	require.True(t, dev.isLocal("http://localhost:8080/@writer"))
	require.False(t, dev.isLocal("http://localhost:8081/@writer"))
}

// TestRemoteProfilePopularRank reads only FediDB's popular entry
func TestRemoteProfilePopularRank(t *testing.T) {

	profile := model.NewRemoteProfile()
	require.Equal(t, 0, remoteProfilePopularRank(profile))

	profile.AddSource(model.RemoteProfileSource{Name: model.DiscoverySourceFediDB, Reason: DiscoveryReasonPopular, Rank: 7})
	require.Equal(t, 7, remoteProfilePopularRank(profile))

	other := model.NewRemoteProfile()
	other.AddSource(model.RemoteProfileSource{Name: model.DiscoverySourceOwncast, Reason: DiscoveryReasonStreamer, Rank: 1})
	require.Equal(t, 0, remoteProfilePopularRank(other))
}

// TestUniqueStrings drops blanks and repeats, keeping the first order
func TestUniqueStrings(t *testing.T) {
	require.Equal(t, []string{"a", "b"}, uniqueStrings([]string{"a", "", "b", "a"}))
	require.Equal(t, []string{}, uniqueStrings(nil))
}

// TestBlockingOwners counts an owner only for an unexpired BLOCK of the actor's keys, judges each owner's rules
// alone, and never counts an admin-tier rule
func TestBlockingOwners(t *testing.T) {

	now := time.Now()
	viewer := "https://local.example/@viewer"
	keys := model.ActorMatchKeys(viewer)
	actorKey := model.RuleMatchKey(model.RuleTypeActor, viewer)

	blocker := primitive.NewObjectID()
	expired := primitive.NewObjectID()
	muter := primitive.NewObjectID()
	other := primitive.NewObjectID()

	rules := []model.RuleSummary{
		{RuleID: primitive.NewObjectID(), UserID: blocker, Type: model.RuleTypeActor, Action: model.RuleActionBlock, MatchKey: actorKey},
		{RuleID: primitive.NewObjectID(), UserID: expired, Type: model.RuleTypeActor, Action: model.RuleActionBlock, MatchKey: actorKey, ExpireDate: now.Add(-time.Hour).Unix()},
		{RuleID: primitive.NewObjectID(), UserID: muter, Type: model.RuleTypeActor, Action: model.RuleActionMute, MatchKey: actorKey},
		{RuleID: primitive.NewObjectID(), UserID: other, Type: model.RuleTypeActor, Action: model.RuleActionBlock, MatchKey: model.RuleMatchKey(model.RuleTypeActor, "https://local.example/@someone")},
		{RuleID: primitive.NewObjectID(), Type: model.RuleTypeActor, Action: model.RuleActionBlock, MatchKey: actorKey},
	}

	result := blockingOwners(rules, keys, now)

	require.Equal(t, map[primitive.ObjectID]bool{blocker: true}, result)
}

// TestSuggestionInterests matches by NormalizeHashtag on both sides, answers in the User's spelling and follow
// order, and widens the query to every stored spelling
func TestSuggestionInterests(t *testing.T) {

	follows := []model.TagFollow{
		{Name: "Writing", Value: "writing"},
		{Name: "#Café", Value: "cafe"},
		{Name: "science-fiction", Value: "sciencefiction"},
		{Name: "writing", Value: "writing"}, // the same tag twice
		{Name: "", Value: "poetry"},
		{Name: "bad", Value: "123"}, // not a hashtag
	}

	interests := newSuggestionInterests(follows)
	require.False(t, interests.isEmpty())

	require.Equal(t, []string{"Writing", "poetry"}, interests.match([]string{"poetry", "WRITING", "#writing", "books"}), "the User's spelling, in follow order, each once")
	require.Equal(t, []string{"Café"}, interests.match([]string{"café"}))
	require.Equal(t, []string{"science-fiction"}, interests.match([]string{"science-fiction"}), "a ToToken spelling with a hyphen still matches")
	require.Empty(t, interests.match([]string{"books", ""}))

	spellings := interests.spellings()
	for _, value := range []string{"writing", "Writing", "cafe", "Café", "café", "sciencefiction", "science-fiction", "poetry"} {
		require.Contains(t, spellings, value)
	}

	require.True(t, newSuggestionInterests(nil).isEmpty())
}

// TestSuggestionMerger_InterestOnly keeps an account suggested only for the User's interests, with no source
func TestSuggestionMerger_InterestOnly(t *testing.T) {

	merger := newSuggestionMerger()
	merger.get("https://remote.example/users/a").AddSource(model.SuggestionSourceMostFollowed)
	merger.get("https://remote.example/users/b").AddInterest("writing")
	merger.get("https://remote.example/users/a").AddInterest("poetry")

	list := merger.list()
	require.Len(t, list, 2)
	require.Equal(t, []string{"poetry"}, list[0].Interests)
	require.True(t, list[1].IsInterestOnly())
	require.Equal(t, []string{}, list[1].Sources)
}

// TestCountCollections counts each person once per account, however many rows or publications they have
func TestCountCollections(t *testing.T) {

	one := primitive.NewObjectID()
	two := primitive.NewObjectID()
	twin := primitive.NewObjectID() // a second publication run by the same person as `two`

	row := func(owner primitive.ObjectID, actorID string) model.Recommendation {
		return model.Recommendation{UserID: owner, ActorID: actorID}
	}

	people := map[primitive.ObjectID]string{one: "email:one@example.com", two: "email:two@example.com", twin: "email:two@example.com"}

	counts := countCollections([]model.Recommendation{
		row(one, "a"), row(two, "a"), row(two, "a"), row(one, "b"), row(one, ""), row(primitive.NilObjectID, "c"),
		row(twin, "a"), row(twin, "d"), row(two, "d"),
	}, people)

	require.Equal(t, map[string]int{"a": 2, "b": 1, "d": 1}, counts, "two publications of one person count once")

	// An owner nobody named stands for themself
	stranger := primitive.NewObjectID()
	require.Equal(t, map[string]int{"e": 2}, countCollections([]model.Recommendation{row(one, "e"), row(stranger, "e")}, people))
}

// TestSuggestionPersonKey groups publications by email address, ignoring case and spacing, and never groups accounts without one
func TestSuggestionPersonKey(t *testing.T) {

	first, second := model.NewUser(), model.NewUser()
	first.EmailAddress = " Writer@Example.com "
	second.EmailAddress = "writer@example.com"
	require.Equal(t, suggestionPersonKey(&first), suggestionPersonKey(&second))

	first.EmailAddress, second.EmailAddress = "", ""
	require.NotEqual(t, suggestionPersonKey(&first), suggestionPersonKey(&second))
}

// TestSuggestionCollectionCounts_Cache reuses a load until it expires, and does not keep a failed load
func TestSuggestionCollectionCounts_Cache(t *testing.T) {

	now := time.Now()
	loads := 0
	var cache suggestionCollectionCounts

	load := func() (map[string]int, error) {
		loads++
		return map[string]int{"a": loads}, nil
	}

	first, err := cache.get(now, load)
	require.NoError(t, err)
	require.Equal(t, 1, first["a"])

	again, err := cache.get(now.Add(suggestionCollectionTTL-time.Second), load)
	require.NoError(t, err)
	require.Equal(t, 1, again["a"], "reused inside the TTL")
	require.Equal(t, 1, loads)

	expired, err := cache.get(now.Add(suggestionCollectionTTL), load)
	require.NoError(t, err)
	require.Equal(t, 2, expired["a"], "read again once it expires")

	cache.clear()
	_, err = cache.get(now, load)
	require.NoError(t, err)
	require.Equal(t, 3, loads, "clear forces a read")

	// A failed load is returned and not kept
	cache.clear()
	_, err = cache.get(now, func() (map[string]int, error) { return nil, derp.Internal("test", "boom") })
	require.Error(t, err)

	recovered, err := cache.get(now, load)
	require.NoError(t, err)
	require.Equal(t, 4, recovered["a"])
}

// TestRemoteProfileDirectoryCount counts discovery listings other than FediDB's, once each, while they are fresh
func TestRemoteProfileDirectoryCount(t *testing.T) {

	now := time.Now()
	fresh := now.Add(-time.Hour).Unix()
	stale := now.Add(-2 * remoteProfilePopularMaxAge).Unix()

	profile := model.NewRemoteProfile()
	add := func(name string, date int64) {
		profile.Sources[model.RemoteProfileSourceKey(name)] = model.RemoteProfileSource{Name: name, Date: date}
	}

	add(model.DiscoverySourceFediDB, fresh)
	add("directory:mastodon.social", fresh)
	add("directory:other.example", fresh)
	add("directory:old.example", stale)
	add(model.DiscoverySourceOwncast, fresh)
	add(suggestionRefreshSourceName, fresh) // a queued read is not a listing
	add("directory:", fresh)
	add("made-up-source", fresh)

	require.Equal(t, 3, remoteProfileDirectoryCount(profile, now))
	require.Equal(t, 0, remoteProfileDirectoryCount(model.NewRemoteProfile(), now))
}

// TestApplyProfileSignals reads pins, listings, and an opt-in from the loaded records, and counts an opt-in only when both flags are TRUE
func TestApplyProfileSignals(t *testing.T) {

	now := time.Now()
	yes, no := true, false

	listed := model.NewRemoteProfile()
	listed.ActorID = "https://remote.example/users/listed"
	listed.PinnedIDs = []string{"a", "b"}
	listed.Discoverable, listed.Indexable = &yes, &yes
	listed.Sources[model.RemoteProfileSourceKey("directory:remote.example")] = model.RemoteProfileSource{Name: "directory:remote.example", Date: now.Unix()}

	half := model.NewRemoteProfile()
	half.ActorID = "https://remote.example/users/half"
	half.Discoverable, half.Indexable = &yes, nil

	silent := model.NewRemoteProfile()
	silent.ActorID = "https://remote.example/users/silent"
	silent.Discoverable, silent.Indexable = &yes, &no

	localID := primitive.NewObjectID()
	result := SuggestionList{
		Users:    map[primitive.ObjectID]model.User{localID: {UserID: localID, IsDiscoverable: true, IsIndexable: true}},
		Profiles: map[string]model.RemoteProfile{listed.ActorID: listed, half.ActorID: half, silent.ActorID: silent},
	}

	candidates := []model.SuggestionCandidate{{ActorID: listed.ActorID}, {ActorID: half.ActorID}, {ActorID: silent.ActorID}, {ActorID: "local", LocalUserID: localID}, {ActorID: "unknown"}}
	applyProfileSignals(candidates, &result, now)

	require.Equal(t, model.SuggestionCandidate{ActorID: listed.ActorID, PinnedCount: 2, DirectoryCount: 1, OptedIn: true}, candidates[0])
	require.False(t, candidates[1].OptedIn, "an unpublished indexable flag is not an opt-in")
	require.False(t, candidates[2].OptedIn)
	require.True(t, candidates[3].OptedIn)
	require.False(t, candidates[4].HasSignals())
}
