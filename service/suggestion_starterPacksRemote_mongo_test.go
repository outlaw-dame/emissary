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

// TestSuggestion_StarterPacksRemote offers a fedidevs.com pack only while the Domain reads that source, with
// topics inferred from its members, and shows only the members whose own profile may be recommended today
// and that a follow suggestion could show.  It runs against the local replica set and skips without it.
func TestSuggestion_StarterPacksRemote(t *testing.T) {

	database := newDomainTestDatabase(t)
	ctx := context.Background()
	now := time.Now()

	insert := func(collection string, document bson.M) {
		document["deleteDate"] = 0
		_, err := database.Collection(collection).InsertOne(ctx, document)
		require.NoError(t, err)
	}

	actor := func(username string) string { return "https://games.example/users/" + username }
	handleOf := func(username string) string { return "@" + username + "@games.example" }

	profile := func(username string, discoverable bool, activeUntil int64, tags []string) {
		insert("RemoteProfile", bson.M{
			"_id": primitive.NewObjectID(), "actorId": actor(username), "handle": handleOf(username), "name": "Name of " + username,
			"discoverable": discoverable, "featuredTags": tags,
			"isBot": false, "isSuspended": false, "isMemorial": false, "movedTo": "", "isOptedOut": false, "isUnavailable": false,
			"activeUntil": activeUntil, "fetchedDate": now.Unix(), "sources": bson.M{},
		})
	}

	active := now.Add(24 * time.Hour).Unix()

	profile("aeva", true, active, []string{"gamedev", "webgl"})
	profile("kenney", true, active, []string{"GameDev"})
	profile("refuses", false, active, []string{"gamedev"})
	profile("quiet", true, now.Add(-time.Hour).Unix(), []string{"gamedev"})
	profile("followed", true, active, []string{"webgl"})

	pack := func(sourceURL string, fetchedDate int64, members ...string) {
		handles := make([]string, 0, len(members))
		for _, member := range members {
			handles = append(handles, handleOf(member))
		}
		insert("RemotePack", bson.M{
			"_id": primitive.NewObjectID(), "sourceUrl": sourceURL, "source": model.DiscoverySourceFediDevs,
			"name": "Pack at " + sourceURL, "members": handles, "rank": 1, "fetchedDate": fetchedDate,
		})
	}

	pack("https://fedidevs.com/s/fresh/", now.Unix(), "aeva", "unread", "refuses", "quiet", "followed", "kenney")
	pack("https://fedidevs.com/s/stale/", now.Add(-4*24*time.Hour).Unix(), "aeva", "kenney")

	viewerID := primitive.NewObjectID()
	insert("User", bson.M{"_id": viewerID, "username": "viewer", "profileUrl": suggestionTestHost + "/@viewer", "isPublic": true})
	insert("TagFollow", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "name": "GameDev", "value": "gamedev", "createDate": 1})
	insert("Following", bson.M{"_id": primitive.NewObjectID(), "userId": viewerID, "profileUrl": actor("followed"), "url": actor("followed"), "isPublic": false})

	session := spoolingSession{Session: newStreamTokenSession(t, database), tasks: postcommit.NewTasks()}

	// A Domain that does not read fedidevs.com offers none of its packs
	service := newSuggestionTestService(nil)

	viewer := model.NewUser()
	require.NoError(t, service.userService.LoadByID(session, viewerID, &viewer))

	list, err := service.StarterPacks(session, &viewer, 10, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Empty(t, list.Packs)

	domainService := NewDomain()
	writableDomain := model.NewWritableDomain()
	writableDomain.Data[model.DomainDataDiscoverySources] = model.DiscoverySourceFediDevs
	domainService.publish(writableDomain)

	service = newSuggestionTestService(&domainService)

	list, err = service.StarterPacks(session, &viewer, 10, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Len(t, list.Packs, 1, "a pack its source stopped listing is not offered")

	offered := list.Packs[0]
	require.True(t, offered.IsRemote())
	require.Equal(t, "https://fedidevs.com/s/fresh/", offered.Remote.SourceURL)
	require.True(t, offered.TopicsInferred)
	require.Equal(t, []string{"gamedev", "webgl"}, offered.Topics, "hashtags two recommendable members feature")
	require.Equal(t, []string{"GameDev"}, offered.MatchedTags)

	members := make([]string, 0, len(offered.Members))
	for _, member := range offered.Members {
		members = append(members, member.ActorID)
		require.Empty(t, member.RecommendedBy, "nobody here picked a remote pack's members")
	}

	require.Equal(t, []string{actor("aeva"), actor("kenney")}, members, "in the page's order, and only members whose profile may be recommended and that the viewer does not follow")
	require.Equal(t, "Name of aeva", list.Profiles[actor("aeva")].Name)
	require.Empty(t, session.tasks.Drain(), "a starter pack never queues a read")

	// Topics derived from a pack's name and description come first; its members' hashtags are not consulted
	insert("RemotePack", bson.M{
		"_id": primitive.NewObjectID(), "sourceUrl": "https://fedidevs.com/s/derived/", "source": model.DiscoverySourceFediDevs,
		"name": "Game Developers", "members": []string{handleOf("kenney")}, "topics": []string{"gamedev"}, "topicsDerived": true,
		"rank": 2, "fetchedDate": now.Unix(),
	})

	// A pack whose text names no topic, and whose members share none, is offered only on request
	profile("solo", true, active, []string{"knitting"})
	insert("RemotePack", bson.M{
		"_id": primitive.NewObjectID(), "sourceUrl": "https://fedidevs.com/s/untopiced/", "source": model.DiscoverySourceFediDevs,
		"name": "Friends", "members": []string{handleOf("solo")}, "topics": []string{}, "topicsDerived": false,
		"rank": 3, "fetchedDate": now.Unix(),
	})

	list, err = service.StarterPacks(session, &viewer, 10, now, false, model.LanguageFilter{})
	require.NoError(t, err)
	require.Len(t, list.Packs, 2)
	require.Equal(t, "https://fedidevs.com/s/derived/", list.Packs[1].Remote.SourceURL, "fewer members, so second")
	require.True(t, list.Packs[1].TopicsDerived)
	require.False(t, list.Packs[1].TopicsInferred)
	require.Equal(t, []string{"gamedev"}, list.Packs[1].Topics)

	list, err = service.StarterPacks(session, &viewer, 10, now, true, model.LanguageFilter{})
	require.NoError(t, err)
	require.Len(t, list.Packs, 3)
	require.Equal(t, "https://fedidevs.com/s/untopiced/", list.Packs[2].Remote.SourceURL, "an untopiced pack comes after every match")
	require.Empty(t, list.Packs[2].Topics)
	require.Empty(t, list.Packs[2].MatchedTags)
}
