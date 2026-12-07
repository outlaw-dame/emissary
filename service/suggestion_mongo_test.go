package service

import (
	"context"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run against the local replica set and skip without it.  Records are inserted raw, so no Save
// side effect (notifications, federation, index rebuilds) runs; the pure rules are pinned in suggestion_test.go.

const suggestionTestHost = "https://local.example"

// newSuggestionTestService returns a Suggestion service wired with every service Query reads, for a test database
func newSuggestionTestService(domain *Domain) *Suggestion {
	return &Suggestion{
		domainService:         domain,
		userService:           &User{},
		followingService:      &Following{privilegeService: &Privilege{}, circleService: &Circle{}},
		recommendationService: &Recommendation{userService: &User{}, remoteProfileService: &RemoteProfile{}, host: suggestionTestHost},
		remoteProfileService:  &RemoteProfile{},
		ruleService:           &Rule{},
		tagFollowService:      &TagFollow{},
		host:                  suggestionTestHost,
	}
}

// TestSuggestionDismissal_UniqueIndex refuses a second row for the same account and User
func TestSuggestionDismissal_UniqueIndex(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.SuggestionDismissal(ctx, database))

	collection := database.Collection("SuggestionDismissal")
	userID := primitive.NewObjectID()
	row := func() bson.M {
		return bson.M{"_id": primitive.NewObjectID(), "userId": userID, "actorId": "https://remote.example/users/a", "createDate": 1}
	}

	_, err := collection.InsertOne(ctx, row())
	require.NoError(t, err)

	_, err = collection.InsertOne(ctx, row())
	require.True(t, mongo.IsDuplicateKeyError(err), "a second row for the same account is refused")
}

// TestSuggestion_ConcurrentDismissalsMakeOneRow dismisses one account from several servers at once
func TestSuggestion_ConcurrentDismissalsMakeOneRow(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SuggestionDismissal(context.Background(), database))

	userID := primitive.NewObjectID()
	actorID := "https://remote.example/users/a"

	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			// Each writer gets its own session and service, as a second server would
			session := newStreamTokenSession(t, database)
			require.NoError(t, newSuggestionTestService(nil).Dismiss(session, userID, actorID))
		})
	}

	wait.Wait()

	count, err := database.Collection("SuggestionDismissal").CountDocuments(context.Background(), bson.M{"userId": userID})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	// Deleting the User removes their dismissals, and nobody else's
	other := primitive.NewObjectID()
	session := newStreamTokenSession(t, database)
	require.NoError(t, newSuggestionTestService(nil).Dismiss(session, other, actorID))
	require.NoError(t, newSuggestionTestService(nil).DeleteByUserID(session, userID))

	count, err = database.Collection("SuggestionDismissal").CountDocuments(context.Background(), bson.M{})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

// TestSuggestion_Query builds suggestions from every source, merges them, orders them, and leaves out
// everything the User follows, blocks, or dismissed, and everyone who refuses
func TestSuggestion_Query(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	now := time.Now()

	insert := func(collection string, document bson.M) {
		document["deleteDate"] = 0
		_, err := database.Collection(collection).InsertOne(ctx, document)
		require.NoError(t, err)
	}

	local := func(username string) string { return suggestionTestHost + "/@" + username }
	remote := func(username string) string { return "https://remote.example/users/" + username }

	addUser := func(username string, accountType string, isPublic bool, isDiscoverable bool, noRecommend bool) primitive.ObjectID {
		userID := primitive.NewObjectID()
		insert("User", bson.M{
			"_id": userID, "username": username, "displayName": username, "profileUrl": local(username),
			"accountType": accountType, "isPublic": isPublic, "isDiscoverable": isDiscoverable, "noRecommend": noRecommend,
		})
		return userID
	}

	follow := func(userID primitive.ObjectID, actorID string, isPublic bool) {
		insert("Following", bson.M{"_id": primitive.NewObjectID(), "userId": userID, "profileUrl": actorID, "url": actorID, "isPublic": isPublic})
	}

	viewerID := addUser("viewer", model.AccountTypeStandard, true, false, false)
	friendA := addUser("friend-a", model.AccountTypeStandard, true, true, false)
	friendB := addUser("friend-b", model.AccountTypeStandard, true, true, false)
	paperID := addUser("paper", model.AccountTypeWriter, true, true, false)
	addUser("local-good", model.AccountTypeStandard, true, true, false)
	addUser("local-shy", model.AccountTypeStandard, true, false, false)
	addUser("local-norec", model.AccountTypeWriter, true, true, true)
	blockerID := addUser("local-blocker", model.AccountTypeStandard, true, true, false)

	// The viewer follows two friends, a publication, and one remote account
	follow(viewerID, local("friend-a"), true)
	follow(viewerID, local("friend-b"), true)
	follow(viewerID, local("paper"), true)
	follow(viewerID, remote("already"), false)

	// Both friends publicly follow these; private follows never count
	for _, friendID := range []primitive.ObjectID{friendA, friendB} {
		for _, actorID := range []string{remote("good"), remote("unread"), local("local-good"), local("local-blocker"), local("local-shy"), remote("already"), remote("blocked"), remote("dismissed"), local("viewer")} {
			follow(friendID, actorID, true)
		}
		follow(friendID, remote("private"), false)
	}

	// Only friend A follows this one
	follow(friendA, remote("lonely"), true)

	// The publication recommends a remote account never read, and a local User who refused recommendations
	insert("Recommendation", bson.M{"_id": primitive.NewObjectID(), "userId": paperID, "actorId": remote("picked"), "rank": 1, "removedDate": 0})
	insert("Recommendation", bson.M{"_id": primitive.NewObjectID(), "userId": paperID, "actorId": local("local-norec"), "rank": 2, "removedDate": 0})

	// Remote profiles: one recommendable, one popular on FediDB, and one popular that refuses
	profile := func(actorID string, discoverable bool, sources bson.M) {
		insert("RemoteProfile", bson.M{
			"_id": primitive.NewObjectID(), "actorId": actorID, "discoverable": discoverable,
			"isBot": false, "isSuspended": false, "isMemorial": false, "movedTo": "", "isOptedOut": false, "isUnavailable": false,
			"activeUntil": now.Add(24 * time.Hour).Unix(), "fetchedDate": now.Unix(), "sources": sources,
		})
	}

	popular := func(rank int) bson.M {
		return bson.M{model.DiscoverySourceFediDB: bson.M{"name": model.DiscoverySourceFediDB, "reason": DiscoveryReasonPopular, "rank": rank, "date": now.Unix()}}
	}

	profile(remote("good"), true, bson.M{})
	profile(remote("picked"), true, bson.M{}) // A list shows only accounts whose own actor was read, so the pick needs a profile
	profile(remote("popular"), true, popular(2))
	profile(remote("popular-refuses"), false, popular(1))

	// FediDB listed this one, but not for four days, so it is no longer most_followed
	stale := popular(1)
	stale[model.DiscoverySourceFediDB].(bson.M)["date"] = now.Add(-4 * 24 * time.Hour).Unix()
	profile(remote("popular-stale"), true, stale)

	// A local account that the friends follow blocks the viewer
	insert("Rule", bson.M{"_id": primitive.NewObjectID(), "userId": blockerID, "type": model.RuleTypeActor, "action": model.RuleActionBlock, "trigger": local("viewer"), "matchKey": model.RuleMatchKey(model.RuleTypeActor, local("viewer")), "expireDate": 0})

	// The viewer blocks one account and dismissed another
	insert("Rule", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "type": model.RuleTypeActor, "action": model.RuleActionBlock, "trigger": remote("blocked"), "matchKey": model.RuleMatchKey(model.RuleTypeActor, remote("blocked")), "expireDate": 0})

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := newSuggestionTestService(nil)
	require.NoError(t, service.Dismiss(session, viewerID, remote("dismissed")))

	viewer := model.NewUser()
	require.NoError(t, service.userService.LoadByID(session, viewerID, &viewer))

	list, err := service.Query(session, &viewer, 40, now, false, model.LanguageFilter{})
	require.NoError(t, err)

	actorIDs := make([]string, 0, len(list.Candidates))
	for _, candidate := range list.Candidates {
		actorIDs = append(actorIDs, candidate.ActorID)
	}

	// The publication's pick first, then friends_of_friends (by actor id at equal counts), then popular
	require.Equal(t, []string{remote("picked"), local("local-good"), remote("good"), remote("popular")}, actorIDs)

	picked := list.Candidates[0]
	require.Equal(t, []string{}, picked.Sources, "a publication's pick has no standard source")
	require.Equal(t, []primitive.ObjectID{paperID}, picked.RecommendedBy)
	require.Contains(t, list.Publications, paperID)

	require.Equal(t, []string{model.SuggestionSourceFriendsOfFriends}, list.Candidates[1].Sources)
	require.Equal(t, 2, list.Candidates[1].FriendCount)
	require.False(t, list.Candidates[1].LocalUserID.IsZero(), "a local candidate names its User")
	require.Contains(t, list.Users, list.Candidates[1].LocalUserID)

	require.Equal(t, []string{model.SuggestionSourceMostFollowed}, list.Candidates[3].Sources)
	require.Equal(t, 2, list.Candidates[3].PopularRank)

	// A friends_of_friends account never read is queued for a read, and left out this time
	require.Len(t, session.tasks.Drain(), 1)

	// Asked again, by this server or another, it is not queued again until remoteProfileRequeueAfter passes
	_, err = service.Query(session, &viewer, 40, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Empty(t, session.tasks.Drain())

	_, err = service.Query(session, &viewer, 40, now.Add(remoteProfileRequeueAfter+time.Minute), false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Len(t, session.tasks.Drain(), 1)
}

// TestRemoteProfile_QueueUnreadMovesOn queues the first unread actors, then the next ones on the next request,
// so actors that can never be read do not hold back the rest; and servers racing over one list queue each
// actor once
func TestRemoteProfile_QueueUnreadMovesOn(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.RemoteProfileQueued(context.Background(), database))

	now := time.Now()
	actorIDs := []string{"https://a.example/1", "https://a.example/2", "https://a.example/3", "https://a.example/4", "https://a.example/5"}
	source := model.RemoteProfileSource{Name: "suggestions", Reason: "friends"}

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := &RemoteProfile{}

	queued, err := service.QueueUnread(session, actorIDs, source, 2, now)
	require.NoError(t, err)
	require.Equal(t, 2, queued)

	queued, err = service.QueueUnread(session, actorIDs, source, 2, now)
	require.NoError(t, err)
	require.Equal(t, 2, queued, "the next request queues the next two")

	queued, err = service.QueueUnread(session, actorIDs, source, 2, now)
	require.NoError(t, err)
	require.Equal(t, 1, queued)

	queued, err = service.QueueUnread(session, actorIDs, source, 2, now)
	require.NoError(t, err)
	require.Equal(t, 0, queued, "everything was queued lately")

	require.Len(t, session.tasks.Drain(), 5)

	// Eight servers at once, after the window: each actor is claimed by exactly one of them
	later := now.Add(remoteProfileRequeueAfter + time.Minute)
	total := make(chan int, 8)

	var wait sync.WaitGroup
	for range 8 {
		wait.Go(func() {
			other := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
			count, err := (&RemoteProfile{}).QueueUnread(other, actorIDs, source, len(actorIDs), later)
			require.NoError(t, err)
			total <- count
		})
	}

	wait.Wait()
	close(total)

	sum := 0
	for count := range total {
		sum += count
	}

	require.Equal(t, len(actorIDs), sum)
}

// TestSuggestion_DismissalCap stops recording dismissals past suggestionMaxDismissals
func TestSuggestion_DismissalCap(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	require.NoError(t, indexsync.SuggestionDismissal(ctx, database))

	userID := primitive.NewObjectID()
	rows := make([]any, 0, suggestionMaxDismissals)

	for index := range suggestionMaxDismissals {
		rows = append(rows, bson.M{"_id": primitive.NewObjectID(), "userId": userID, "actorId": "https://remote.example/users/" + strconv.Itoa(index), "createDate": 1})
	}

	_, err := database.Collection("SuggestionDismissal").InsertMany(ctx, rows)
	require.NoError(t, err)

	session := newStreamTokenSession(t, database)
	require.NoError(t, newSuggestionTestService(nil).Dismiss(session, userID, "https://remote.example/users/one-more"))

	count, err := database.Collection("SuggestionDismissal").CountDocuments(ctx, bson.M{"userId": userID})
	require.NoError(t, err)
	require.Equal(t, int64(suggestionMaxDismissals), count)
}

// TestSuggestion_QueryInterests suggests accounts that feature the hashtags the User follows, only when asked,
// and only those that consent: a recommendable remote profile and a public, discoverable local User
func TestSuggestion_QueryInterests(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	now := time.Now()

	insert := func(collection string, document bson.M) {
		document["deleteDate"] = 0
		_, err := database.Collection(collection).InsertOne(ctx, document)
		require.NoError(t, err)
	}

	local := func(username string) string { return suggestionTestHost + "/@" + username }
	remote := func(username string) string { return "https://remote.example/users/" + username }

	addUser := func(username string, isDiscoverable bool, hashtags []string) primitive.ObjectID {
		userID := primitive.NewObjectID()
		insert("User", bson.M{
			"_id": userID, "username": username, "displayName": username, "profileUrl": local(username),
			"accountType": model.AccountTypeStandard, "isPublic": true, "isDiscoverable": isDiscoverable, "hashtags": hashtags,
		})
		return userID
	}

	profile := func(actorID string, activeUntil int64, tags []string) {
		insert("RemoteProfile", bson.M{
			"_id": primitive.NewObjectID(), "actorId": actorID, "featuredTags": tags,
			"isBot": false, "isSuspended": false, "isMemorial": false, "movedTo": "", "isOptedOut": false, "isUnavailable": false,
			"activeUntil": activeUntil, "fetchedDate": now.Unix(), "sources": bson.M{},
		})
	}

	viewerID := addUser("viewer", false, []string{"Writing"})
	addUser("local-writer", true, []string{"Writing", "Books"})
	addUser("local-shy", false, []string{"writing"})

	profile(remote("two-tags"), now.Add(time.Hour).Unix(), []string{"poetry", "writing"})
	profile(remote("busy"), now.Add(48*time.Hour).Unix(), []string{"writing"})
	profile(remote("quiet"), now.Add(-time.Hour).Unix(), []string{"writing"})
	profile(remote("other"), now.Add(time.Hour).Unix(), []string{"cooking"})

	insert("TagFollow", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "name": "Writing", "value": "writing", "createDate": 2})
	insert("TagFollow", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "name": "poetry", "value": "poetry", "createDate": 1})

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := newSuggestionTestService(nil)

	viewer := model.NewUser()
	require.NoError(t, service.userService.LoadByID(session, viewerID, &viewer))

	// Not asked: nothing is suggested for an interest
	list, err := service.Query(session, &viewer, 40, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Empty(t, list.Candidates)

	// Asked: two matched tags first, then one, the most recently active first; the local User has no activity date
	list, err = service.Query(session, &viewer, 40, now, true, model.LanguageFilter{})
	require.NoError(t, err)

	actorIDs := make([]string, 0, len(list.Candidates))
	for _, candidate := range list.Candidates {
		actorIDs = append(actorIDs, candidate.ActorID)
		require.True(t, candidate.IsInterestOnly(), candidate.ActorID)
	}

	require.Equal(t, []string{remote("two-tags"), remote("busy"), local("local-writer")}, actorIDs)
	require.Equal(t, []string{"Writing", "poetry"}, list.Candidates[0].Interests, "the User's spelling, in follow order")
	require.Equal(t, []string{"Writing"}, list.Candidates[2].Interests)
	require.False(t, list.Candidates[2].LocalUserID.IsZero())
	require.Empty(t, session.tasks.Drain(), "an interest never queues a read")
}

// TestSuggestion_QueryCollectionsAndSignals proves the collection count ranks and suggests (two lists at least),
// that pins, directories, and opt-ins rank, that none of it applies without include_interests, and that an
// account that refuses, was dismissed, or is blocked is never ranked or shown however many lists name it
func TestSuggestion_QueryCollectionsAndSignals(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	now := time.Now()

	insert := func(collection string, document bson.M) {
		document["deleteDate"] = 0
		_, err := database.Collection(collection).InsertOne(ctx, document)
		require.NoError(t, err)
	}

	local := func(username string) string { return suggestionTestHost + "/@" + username }
	remote := func(username string) string { return "https://remote.example/users/" + username }

	addUser := func(username string, accountType string, isPublic bool, isDiscoverable bool, noRecommend bool) primitive.ObjectID {
		userID := primitive.NewObjectID()
		insert("User", bson.M{
			"_id": userID, "username": username, "displayName": username, "profileUrl": local(username),
			"accountType": accountType, "isPublic": isPublic, "isDiscoverable": isDiscoverable, "noRecommend": noRecommend,
		})
		return userID
	}

	// A remote profile that has been read (a row on a list is hidden until then), with the flags and sources given
	profile := func(username string, fields bson.M) {
		document := bson.M{
			"_id": primitive.NewObjectID(), "actorId": remote(username), "fetchedDate": now.Unix(),
			"isBot": false, "isSuspended": false, "isMemorial": false, "movedTo": "", "isOptedOut": false, "isUnavailable": false,
			"activeUntil": now.Add(time.Hour).Unix(), "sources": bson.M{},
		}
		for key, value := range fields {
			document[key] = value
		}
		insert("RemoteProfile", document)
	}

	source := func(name string) bson.M {
		return bson.M{model.RemoteProfileSourceKey(name): bson.M{"name": name, "reason": "writer", "date": now.Unix()}}
	}

	viewerID := addUser("viewer", model.AccountTypeStandard, true, false, false)

	// Four publications on the server, and one that is hidden and so never counts
	pubs := []primitive.ObjectID{
		addUser("pub-1", model.AccountTypeWriter, true, true, false),
		addUser("pub-2", model.AccountTypeWriter, true, true, false),
		addUser("pub-3", model.AccountTypeWriter, true, true, false),
		addUser("pub-4", model.AccountTypeWriter, true, true, false),
	}
	hidden := addUser("pub-hidden", model.AccountTypeWriter, true, false, false)
	privatePub := addUser("pub-private", model.AccountTypeWriter, false, true, false)

	listed := func(owner primitive.ObjectID, actorID string, removed int64) {
		insert("Recommendation", bson.M{"_id": primitive.NewObjectID(), "userId": owner, "actorId": actorID, "rank": 1, "removedDate": removed})
	}

	list := func(username string, owners ...primitive.ObjectID) {
		for _, owner := range owners {
			listed(owner, remote(username), 0)
		}
	}

	yes := true
	no := false

	// Listed by three publications, with two pins and a directory listing
	profile("star", bson.M{"pinnedIds": []string{"a", "b"}, "sources": source("directory:remote.example")})
	list("star", pubs[0], pubs[1], pubs[2])

	// Listed by two, opted in, and by a hidden and a private publication, which do not count
	profile("pair", bson.M{"discoverable": yes, "indexable": yes})
	list("pair", pubs[0], pubs[1], hidden, privatePub)

	// Listed by one publication that counts: not enough to be suggested
	profile("single", bson.M{})
	list("single", pubs[3], hidden, privatePub)

	// A removed row does not count
	profile("removed", bson.M{})
	list("removed", pubs[0])
	listed(pubs[1], remote("removed"), now.Unix())

	// A listing in a directory alone suggests nothing, and is not consent
	profile("directory-only", bson.M{"sources": source("directory:remote.example")})

	// Everyone who refuses, whatever the number of lists
	profile("refuses", bson.M{"discoverable": no})
	profile("refuses-indexing", bson.M{"indexable": no})
	profile("opted-out", bson.M{"isOptedOut": true})
	profile("dismissed", bson.M{})
	profile("blocked", bson.M{})
	for _, name := range []string{"refuses", "refuses-indexing", "opted-out", "dismissed", "blocked"} {
		list(name, pubs[0], pubs[1], pubs[2], pubs[3])
	}

	// A local publication that turned off recommendations, named by every list
	addUser("local-norec", model.AccountTypeWriter, true, true, true)
	for _, owner := range pubs {
		listed(owner, local("local-norec"), 0)
	}

	// An account never read cannot be seen on a list, so it is not counted
	insert("RemoteProfile", bson.M{"_id": primitive.NewObjectID(), "actorId": remote("unread"), "fetchedDate": 0, "sources": bson.M{}})
	list("unread", pubs[0], pubs[1], pubs[2])

	insert("SuggestionDismissal", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "actorId": remote("dismissed"), "createDate": now.UnixMilli()})
	insert("Rule", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "type": model.RuleTypeActor, "action": model.RuleActionBlock, "trigger": remote("blocked"), "matchKey": model.RuleMatchKey(model.RuleTypeActor, remote("blocked")), "expireDate": 0})

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := newSuggestionTestService(nil)

	viewer := model.NewUser()
	require.NoError(t, service.userService.LoadByID(session, viewerID, &viewer))

	// Not asked: nothing is read, so nothing is suggested for a collection
	result, err := service.Query(session, &viewer, 40, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Empty(t, result.Candidates)

	// Asked: the account in more lists first, and only the accounts in at least two
	result, err = service.Query(session, &viewer, 40, now, true, model.LanguageFilter{})
	require.NoError(t, err)

	actorIDs := make([]string, 0, len(result.Candidates))
	for _, candidate := range result.Candidates {
		actorIDs = append(actorIDs, candidate.ActorID)
	}

	require.Equal(t, []string{remote("star"), remote("pair")}, actorIDs)

	star, pair := result.Candidates[0], result.Candidates[1]
	require.Equal(t, model.SuggestionCandidate{ActorID: remote("star"), Sources: []string{}, FeaturedInCount: 3, PinnedCount: 2, DirectoryCount: 1}, withoutOrder(star))
	require.Equal(t, model.SuggestionCandidate{ActorID: remote("pair"), Sources: []string{}, FeaturedInCount: 2, OptedIn: true}, withoutOrder(pair))
	require.True(t, star.IsInterestOnly())

	// The profiles of both were read for consent, and nothing was queued for a read
	require.Contains(t, result.Profiles, remote("star"))
	require.Empty(t, session.tasks.Drain())
}

// withoutOrder returns a candidate without the order it was found in, which is not what a test compares
func withoutOrder(candidate model.SuggestionCandidate) model.SuggestionCandidate {
	candidate.Order = 0
	return candidate
}
