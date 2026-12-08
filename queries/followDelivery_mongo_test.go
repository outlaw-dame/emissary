package queries

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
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
	require.NoError(t, FollowDeliveryQueued(ctx, collection, owner, followingID, "A", start))
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Equal(t, start.UnixMilli(), queued)
	require.Zero(t, settled)

	// Another User asking about the same Following learns nothing
	queued, settled, err = FollowDeliveryState(ctx, collection, stranger, followingID)
	require.NoError(t, err)
	require.Zero(t, queued)
	require.Zero(t, settled)

	// Another User cannot end the wait either
	changed, err := FollowDeliveryFinished(ctx, collection, stranger, followingID, "A", start.Add(time.Second))
	require.NoError(t, err)
	require.False(t, changed)
	_, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Zero(t, settled)

	// Finishing it ends the wait
	finish := start.Add(5 * time.Second)
	changed, err = FollowDeliveryFinished(ctx, collection, owner, followingID, "A", finish)
	require.NoError(t, err)
	require.True(t, changed)
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Equal(t, start.UnixMilli(), queued)
	require.Equal(t, finish.UnixMilli(), settled)

	// A late report of an earlier finish cannot move it back
	_, err = FollowDeliveryFinished(ctx, collection, owner, followingID, "A", start.Add(time.Second))
	require.NoError(t, err)
	_, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Equal(t, finish.UnixMilli(), settled)

	// A newer Follow (a resume) is in flight again, and the old finish does not hide it
	again := start.Add(time.Hour)
	require.NoError(t, FollowDeliveryQueued(ctx, collection, owner, followingID, "B", again))
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, followingID)
	require.NoError(t, err)
	require.Greater(t, queued, settled)

	// A finish for a Following with no record creates nothing
	other := primitive.NewObjectID()
	changed, err = FollowDeliveryFinished(ctx, collection, owner, other, "A", start)
	require.NoError(t, err)
	require.False(t, changed)
	queued, settled, err = FollowDeliveryState(ctx, collection, owner, other)
	require.NoError(t, err)
	require.Zero(t, queued)
	require.Zero(t, settled)
	count, err := mongoCollection(collection).CountDocuments(ctx, bson.M{"_id": other})
	require.NoError(t, err)
	require.Zero(t, count, "a report must never create a record")

	// A Follow with no token cannot be recorded, and a report with none matches nothing
	require.Error(t, FollowDeliveryQueued(ctx, collection, owner, other, "", start))
	changed, err = FollowDeliveryFinished(ctx, collection, owner, followingID, "", start)
	require.NoError(t, err)
	require.False(t, changed)
}

// TestFollowDelivery_OverlappingFollows is the case the token exists for: the same Following is sent twice, and the
// report of the first must not end the wait for the second
func TestFollowDelivery_OverlappingFollows(t *testing.T) {

	session := newFollowersTestSession(t)
	collection := session.Collection(CollectionFollowDelivery)
	ctx := context.Background()

	owner := primitive.NewObjectID()
	followingID := primitive.NewObjectID()
	start := time.Now()

	inFlight := func() bool {
		queued, settled, err := FollowDeliveryState(ctx, collection, owner, followingID)
		require.NoError(t, err)
		return queued > settled
	}

	require.NoError(t, FollowDeliveryQueued(ctx, collection, owner, followingID, "A", start))
	require.NoError(t, FollowDeliveryQueued(ctx, collection, owner, followingID, "B", start.Add(time.Second)))
	require.True(t, inFlight())

	// The older send reports in, well after the newer one was queued.  It matches nothing.
	changed, err := FollowDeliveryFinished(ctx, collection, owner, followingID, "A", start.Add(10*time.Second))
	require.NoError(t, err)
	require.False(t, changed)
	require.True(t, inFlight(), "an older send must not release a newer Follow")

	// The newer send reports in
	changed, err = FollowDeliveryFinished(ctx, collection, owner, followingID, "B", start.Add(11*time.Second))
	require.NoError(t, err)
	require.True(t, changed)
	require.False(t, inFlight())
}
