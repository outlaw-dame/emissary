package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/postcommit"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestSuggestion_StarterPacks offers the Recommends lists whose topics match hashtags the User follows, ranked
// by matched hashtags and then members, each holding only the accounts a follow suggestion could show.  It runs
// against the local replica set and skips without it.
func TestSuggestion_StarterPacks(t *testing.T) {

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

	addUser := func(username string, accountType string, isDiscoverable bool, noRecommend bool, hashtags []string, topic string) primitive.ObjectID {
		userID := primitive.NewObjectID()
		insert("User", bson.M{
			"_id": userID, "username": username, "displayName": username, "profileUrl": local(username),
			"accountType": accountType, "isPublic": true, "isIndexable": true, "isDiscoverable": isDiscoverable, "noRecommend": noRecommend,
			"hashtags": hashtags, "recommendsTopic": topic, "movedTo": "",
		})
		return userID
	}

	recommend := func(ownerID primitive.ObjectID, actorID string, rank int) {
		insert("Recommendation", bson.M{"_id": primitive.NewObjectID(), "userId": ownerID, "actorId": actorID, "rank": rank, "removedDate": 0})
	}

	profile := func(actorID string, discoverable bool) {
		insert("RemoteProfile", bson.M{
			"_id": primitive.NewObjectID(), "actorId": actorID, "discoverable": discoverable, "name": "Name of " + actorID,
			"isBot": false, "isSuspended": false, "isMemorial": false, "movedTo": "", "isOptedOut": false, "isUnavailable": false,
			"activeUntil": now.Add(24 * time.Hour).Unix(), "fetchedDate": now.Unix(), "sources": bson.M{},
		})
	}

	block := func(ownerID primitive.ObjectID, actorID string) {
		insert("Rule", bson.M{"_id": primitive.NewObjectID(), "userId": ownerID, "type": model.RuleTypeActor, "action": model.RuleActionBlock, "trigger": actorID, "matchKey": model.RuleMatchKey(model.RuleTypeActor, actorID), "expireDate": 0})
	}

	viewerID := addUser("viewer", model.AccountTypeStandard, false, false, nil, "")
	insert("TagFollow", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "name": "Writing", "value": "writing", "createDate": 2})
	insert("TagFollow", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "name": "poetry", "value": "poetry", "createDate": 1})

	// Accounts that may appear on lists
	addUser("local-good", model.AccountTypeWriter, true, false, nil, "")
	addUser("local-norec", model.AccountTypeWriter, true, true, nil, "")
	profile(remote("good"), true)
	profile(remote("refuses"), false)
	profile(remote("followed"), true)
	profile(remote("blocked"), true)
	profile(remote("dismissed"), true)

	// A publication about both hashtags, through its featured hashtags
	paperID := addUser("paper", model.AccountTypeWriter, true, false, []string{"WRITING", "Poetry", "cooking"}, "")
	recommend(paperID, remote("good"), 3)
	recommend(paperID, local("local-good"), 1)
	recommend(paperID, remote("unread"), 2)     // never read: nobody but the owner sees it
	recommend(paperID, remote("refuses"), 4)    // its own actor refuses
	recommend(paperID, local("local-norec"), 5) // turned off "Let publications recommend me"
	recommend(paperID, remote("followed"), 6)   // the viewer follows it already
	recommend(paperID, remote("blocked"), 7)    // the viewer blocks it
	recommend(paperID, remote("dismissed"), 8)  // the viewer dismissed it as a suggestion

	// A publication whose list's own topic is Poetry, though its featured hashtags are about cooking
	zineID := addUser("zine", model.AccountTypeWriter, true, false, []string{"cooking"}, "#poetry")
	recommend(zineID, local("local-good"), 1)

	// A publication whose list's topic is cooking, though it features #writing: the topic decides
	kitchenID := addUser("kitchen", model.AccountTypeWriter, true, false, []string{"writing"}, "cooking")
	recommend(kitchenID, remote("good"), 1)

	// Never offered: not discoverable, blocked by the viewer, blocking the viewer, or with nobody left to show
	shyID := addUser("shy-paper", model.AccountTypeWriter, false, false, []string{"writing"}, "")
	recommend(shyID, remote("good"), 1)

	blockedID := addUser("blocked-paper", model.AccountTypeWriter, true, false, []string{"writing"}, "")
	recommend(blockedID, remote("good"), 1)
	block(viewerID, local("blocked-paper"))

	blockerID := addUser("blocker-paper", model.AccountTypeWriter, true, false, []string{"writing"}, "")
	recommend(blockerID, remote("good"), 1)
	block(blockerID, local("viewer"))

	emptyID := addUser("empty-paper", model.AccountTypeWriter, true, false, []string{"writing"}, "")
	recommend(emptyID, remote("refuses"), 1)

	// The viewer follows one account, blocks one, and dismissed one
	insert("Following", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "profileUrl": remote("followed"), "url": remote("followed"), "isPublic": false})
	block(viewerID, remote("blocked"))

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}
	service := newSuggestionTestService(nil)
	require.NoError(t, service.Dismiss(session, viewerID, remote("dismissed")))

	viewer := model.NewUser()
	require.NoError(t, service.userService.LoadByID(session, viewerID, &viewer))

	list, err := service.StarterPacks(session, &viewer, 10, now, false, model.LanguageFilter{})
	require.NoError(t, err)

	owners := make([]primitive.ObjectID, 0, len(list.Packs))
	for _, pack := range list.Packs {
		owners = append(owners, pack.OwnerID())
	}

	require.Equal(t, []primitive.ObjectID{paperID, zineID}, owners, "two matched hashtags first")

	paper := list.Packs[0]
	require.Equal(t, []string{"WRITING", "Poetry", "cooking"}, paper.Topics)
	require.Equal(t, []string{"Writing", "poetry"}, paper.MatchedTags, "the User's spelling, in follow order")

	members := make([]string, 0, len(paper.Members))
	for _, member := range paper.Members {
		members = append(members, member.ActorID)
		require.Equal(t, []primitive.ObjectID{paperID}, member.RecommendedBy)
	}

	require.Equal(t, []string{local("local-good"), remote("good")}, members, "in the owner's order, and only accounts a suggestion could show")
	require.False(t, paper.Members[0].LocalUserID.IsZero())
	require.Contains(t, list.Users, paper.Members[0].LocalUserID)
	require.Equal(t, "Name of "+remote("good"), list.Items[remote("good")].ActorName, "a remote member is described from what is stored")

	zine := list.Packs[1]
	require.Equal(t, []string{"poetry"}, zine.Topics)
	require.Equal(t, []string{"poetry"}, zine.MatchedTags)

	require.Empty(t, session.tasks.Drain(), "a starter pack never queues a read")

	// A User who follows no hashtag is offered nothing, and a limit is kept
	list, err = service.StarterPacks(session, &viewer, 1, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Len(t, list.Packs, 1)

	other := model.NewUser()
	list, err = service.StarterPacks(session, &other, 10, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Empty(t, list.Packs)
}
