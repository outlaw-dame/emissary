package queries

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// Only the first of many racing callers gets to use a code, and a different code is unaffected
func TestGuestCodeUseOnce(t *testing.T) {

	session := newFollowersTestSession(t)
	collection := session.Collection(CollectionGuestCodeUse)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)

	first, err := GuestCodeUseOnce(ctx, collection, "id:one", expires)
	require.NoError(t, err)
	require.True(t, first)

	again, err := GuestCodeUseOnce(ctx, collection, "id:one", expires)
	require.NoError(t, err)
	require.False(t, again)

	other, err := GuestCodeUseOnce(ctx, collection, "id:two", expires)
	require.NoError(t, err)
	require.True(t, other)

	// Twenty at once
	var group sync.WaitGroup
	var lock sync.Mutex
	winners := 0

	for range 20 {
		group.Add(1)
		go func() {
			defer group.Done()
			won, err := GuestCodeUseOnce(ctx, collection, "id:race", expires)
			if err == nil && won {
				lock.Lock()
				winners++
				lock.Unlock()
			}
		}()
	}

	group.Wait()
	require.Equal(t, 1, winners)

	_, err = GuestCodeUseOnce(ctx, collection, "", expires)
	require.Error(t, err, "a code with no ID must never count as used")
}

// A released code can be used again, and releasing one that was never used is harmless
func TestGuestCodeRelease(t *testing.T) {

	session := newFollowersTestSession(t)
	collection := session.Collection(CollectionGuestCodeUse)
	ctx := context.Background()
	expires := time.Now().Add(time.Hour)

	won, err := GuestCodeUseOnce(ctx, collection, "id:release", expires)
	require.NoError(t, err)
	require.True(t, won)

	require.NoError(t, GuestCodeRelease(ctx, collection, "id:release"))
	require.NoError(t, GuestCodeRelease(ctx, collection, "id:never-used"))

	again, err := GuestCodeUseOnce(ctx, collection, "id:release", expires)
	require.NoError(t, err)
	require.True(t, again)

	require.Error(t, GuestCodeRelease(ctx, collection, ""))
}
