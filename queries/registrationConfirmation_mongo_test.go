package queries

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/benpate/data"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

func TestRegistrationConfirmationClaim(t *testing.T) {
	session := newFollowersTestSession(t)
	id := primitive.NewObjectID()
	now := time.Now().UTC().Truncate(time.Millisecond)
	require.NoError(t, ClaimRegistrationConfirmation(session, id, now))
	require.Error(t, ClaimRegistrationConfirmation(session, id, now))
	var receipt struct {
		ExpiresAt time.Time `bson:"expiresAt"`
	}
	require.NoError(t, mongoCollection(session.Collection("RegistrationConfirmation")).FindOne(session.Context(), bson.M{"_id": id}).Decode(&receipt))
	require.True(t, receipt.ExpiresAt.Equal(now.Add(48*time.Hour)))
	require.Error(t, ClaimRegistrationConfirmation(session, primitive.NilObjectID, now))

	// Two simultaneous claims must have one winner at the database boundary.
	raceID := primitive.NewObjectID()
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- ClaimRegistrationConfirmation(session, raceID, now)
		}()
	}
	wg.Wait()
	close(results)
	winners := 0
	for err := range results {
		if err == nil {
			winners++
		}
	}
	require.Equal(t, 1, winners)
}

func TestRegistrationConfirmationClaimRollsBack(t *testing.T) {
	database := newWatchTestDatabase(t)
	ctx := context.Background()
	server := mongodb.NewServer(database)
	id := primitive.NewObjectID()
	now := time.Now()
	// Precreate the collection so this test exercises transactional rollback,
	// not MongoDB's collection-creation behavior inside a transaction.
	require.NoError(t, database.CreateCollection(ctx, "RegistrationConfirmation"))
	rollback := errors.New("synthetic account creation failure")
	_, err := server.WithTransaction(ctx, func(session data.Session) (any, error) {
		if err := ClaimRegistrationConfirmation(session, id, now); err != nil {
			return nil, err
		}
		return nil, rollback
	})
	require.ErrorIs(t, err, rollback)
	count, err := database.Collection("RegistrationConfirmation").CountDocuments(ctx, bson.M{"_id": id})
	require.NoError(t, err)
	require.Zero(t, count)
	_, err = server.WithTransaction(ctx, func(session data.Session) (any, error) {
		return nil, ClaimRegistrationConfirmation(session, id, now)
	})
	require.NoError(t, err)
	count, err = database.Collection("RegistrationConfirmation").CountDocuments(ctx, bson.M{"_id": id})
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}
