package queries

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against a real MongoDB, like the rest of the *_mongo_test.go files here, because the queries
// are upserts and operators ($max) that a fake collection cannot check.  They skip when none is reachable.

func TestFollowDelivery(t *testing.T) {

	session := newFollowersTestSession(t)
	collection := session.Collection(CollectionFollowDelivery)
	ctx := context.Background()

	owner := primitive.NewObjectID()
	stranger := primitive.NewObjectID()
	followingID := primitive.NewObjectID()
	start := time.Now()

	// Nothing recorded means nothing in flight
	queued, settled, err := FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Zero(t, queued)
	require.Zero(t, settled)

	// A queued Follow is in flight
	require.NoError(t, FollowDeliveryQueued(ctx, collection, owner, followingID, start))
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Equal(t, start.UnixMilli(), queued)
	require.Zero(t, settled)

	// Another User asking about the same Following learns nothing
	queued, settled, err = FollowDeliveryState(ctx, collection, stranger, followingID)
	require.NoError(t, err)
	require.Zero(t, queued)
	require.Zero(t, settled)

	// Finishing it ends the wait
	finish := start.Add(5 * time.Second)
	require.NoError(t, FollowDeliveryFinished(ctx, collection, owner, followingID, finish))
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Equal(t, start.UnixMilli(), queued)
	require.Equal(t, finish.UnixMilli(), settled)

	// A late report of an earlier finish cannot move it back
	require.NoError(t, FollowDeliveryFinished(ctx, collection, owner, followingID, start.Add(time.Second)))
	_, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Equal(t, finish.UnixMilli(), settled)

	// A newer Follow (a resume) is in flight again, and the old finish does not hide it
	again := start.Add(time.Hour)
	require.NoError(t, FollowDeliveryQueued(ctx, collection, owner, followingID, again))
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Greater(t, queued, settled)

	// A finish that arrives with no record creates one, owned by the User it names
	other := primitive.NewObjectID()
	require.NoError(t, FollowDeliveryFinished(ctx, collection, owner, other, start))
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, other)
	require.NoError(t, err)
	require.Zero(t, queued)
	require.Equal(t, start.UnixMilli(), settled)
}
