package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
)

// remoteActor returns an actor with its featured hashtags and pins embedded, so nothing is fetched
func remoteActor(id string, summary string, discoverable bool) streams.Document {
	return streams.NewDocument(mapof.Any{
		"id":           id,
		"type":         "Person",
		"name":         "Remote Writer",
		"summary":      summary,
		"discoverable": discoverable,
		"indexable":    true,
		"featuredTags": mapof.Any{
			"type": "Collection",
			"items": []any{
				mapof.Any{"type": "Hashtag", "name": "#Books"},
				mapof.Any{"type": "Hashtag", "name": "#NoAI"}, // a marker is never an interest
				mapof.Any{"type": "Hashtag", "name": "#poetry"},
			},
		},
		"featured": mapof.Any{
			"type": "OrderedCollection",
			"orderedItems": []any{
				mapof.Any{"id": id + "/statuses/1", "type": "Note"},
				mapof.Any{"id": "https://elsewhere.example/statuses/2", "type": "Note"}, // not the actor's own server
			},
		},
	})
}

// TestRemoteProfile_RefreshAndRecommend saves each actor's consent and signals, and recommends only those
// that may be recommended
func TestRemoteProfile_RefreshAndRecommend(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.RemoteProfile(context.Background(), database))
	session := newStreamTokenSession(t, database)
	service := &RemoteProfile{}

	writer := "https://remote.example/users/writer"
	shy := "https://remote.example/users/shy"
	refuser := "https://remote.example/users/refuser"

	profile, err := service.RefreshFromActor(session, remoteActor(writer, "Poems and essays.", true), &model.RemoteProfileSource{Name: "fedidb", Reason: "popular", Date: 1})
	require.NoError(t, err)
	require.Equal(t, []string{"books", "poetry"}, profile.FeaturedTags)
	require.Equal(t, []string{writer + "/statuses/1"}, profile.PinnedIDs)

	_, err = service.RefreshFromActor(session, remoteActor(shy, "Poems.", false), nil)
	require.NoError(t, err)

	_, err = service.RefreshFromActor(session, remoteActor(refuser, "Poems. #NoLLMs", true), nil)
	require.NoError(t, err)

	found, err := service.QueryRecommendableByTags(session, []string{"poetry"}, 10)
	require.NoError(t, err)
	require.Len(t, found, 1, "only the account that asked to be found and refused nothing")
	require.Equal(t, writer, found[0].ActorID)

	// The refuser's signals are never read, only its refusal
	stored := model.NewRemoteProfile()
	require.NoError(t, database.Collection("RemoteProfile").FindOne(context.Background(), bson.M{"actorId": refuser}).Decode(&stored))
	require.True(t, stored.IsOptedOut)
	require.Equal(t, []string{"nollms"}, stored.OptOutMarkers)
	require.Empty(t, stored.FeaturedTags)

	// A second source keeps the first: one profile, both sources
	_, err = service.RefreshFromActor(session, remoteActor(writer, "Poems and essays.", true), &model.RemoteProfileSource{Name: "directory:remote.example", Reason: "writer", Date: 2})
	require.NoError(t, err)

	count, err := database.Collection("RemoteProfile").CountDocuments(context.Background(), bson.M{"actorId": writer})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)

	require.NoError(t, database.Collection("RemoteProfile").FindOne(context.Background(), bson.M{"actorId": writer}).Decode(&stored))
	require.Len(t, stored.Sources, 2)
	require.Equal(t, "popular", stored.Sources["fedidb"].Reason)

	// The account later opts out: it drops from recommendations at once
	_, err = service.RefreshFromActor(session, remoteActor(writer, "Poems. #NoBot", true), nil)
	require.NoError(t, err)

	found, err = service.QueryRecommendableByTags(session, []string{"poetry"}, 10)
	require.NoError(t, err)
	require.Empty(t, found)
}
