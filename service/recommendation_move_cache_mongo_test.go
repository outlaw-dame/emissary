package service

import (
	"context"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/ascache"
	mongodb "github.com/benpate/data-mongo"
	"github.com/benpate/hannibal/streams"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// These tests run move verification through the real cache, over a replica set, because the stale copy
// they are about only exists there.  They skip when no replica set is reachable.

// newCachedMoveClient returns a client that reads the fake servers through the document cache
func newCachedMoveClient(t *testing.T) (streams.Client, *mongo.Database) {

	t.Helper()

	database := newCycleTestDatabase(t)
	client := ascache.New(moveClient{}, nil, mongodb.NewServer(database), model.ActorTypeApplication, primitive.NilObjectID, "move.test", ascache.WithIgnoreHeaders())

	return client, database
}

// ageCachedDocument makes the cached copy of a document look like it was read `age` ago
func ageCachedDocument(t *testing.T, database *mongo.Database, url string, age time.Duration) {

	t.Helper()

	result, err := database.Collection("Document").UpdateMany(context.Background(),
		bson.M{"urls": url},
		bson.M{"$inc": bson.M{"received": -int64(age.Seconds())}},
	)

	require.NoError(t, err)
	require.EqualValues(t, 1, result.MatchedCount, "the document should be cached")
}

// TestVerifyMove_NotJudgedOnAStaleCopy pins that a target read and cached without the alias, which then
// publishes it, verifies on the next Move even though the cached copy is under a minute old
func TestVerifyMove_NotJudgedOnAStaleCopy(t *testing.T) {

	client, database := newCachedMoveClient(t)
	actors := newMoveActors(t)

	// The target is read (and cached) before it lists the old account
	actors.serveNew("")
	_, err := client.Load(actors.new)
	require.NoError(t, err)

	_, err = VerifyMove(client, actors.old)
	require.True(t, IsMoveNotAgreedYet(err), "the target does not agree yet")

	// It then publishes the alias, and the copy we hold is half a minute old
	actors.serveNew(actors.old)
	ageCachedDocument(t, database, actors.new, 30*time.Second)

	moved, err := VerifyMove(client, actors.old)
	require.NoError(t, err)
	require.Equal(t, actors.new, moved)
}

// TestVerifyMove_FetchesAreBoundedPerAccount pins that a flood of Moves naming one target reaches its server
// once, not once per Move, and that a target that never agrees is refused every time
func TestVerifyMove_FetchesAreBoundedPerAccount(t *testing.T) {

	client, database := newCachedMoveClient(t)
	actors := newMoveActors(t)

	actors.serveNew("")
	_, err := client.Load(actors.new)
	require.NoError(t, err)
	ageCachedDocument(t, database, actors.new, time.Minute)

	before := actors.fed.hitsFor("/users/new")

	for range 25 {
		_, err := VerifyMove(client, actors.old)
		require.Error(t, err)
		require.True(t, IsMoveNotAgreedYet(err))
	}

	require.Equal(t, 1, actors.fed.hitsFor("/users/new")-before, "one fresh read of the target, then the cache answers")
	require.Equal(t, 1, actors.fed.hitsFor("/users/old"), "the old account is read once too")
}
