package queries

import (
	"sync"
	"testing"
	"time"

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
	var receipt struct { ExpiresAt time.Time `bson:"expiresAt"` }
	require.NoError(t, mongoCollection(session.Collection("RegistrationConfirmation")).FindOne(session.Context(), bson.M{"_id": id}).Decode(&receipt))
	require.True(t, receipt.ExpiresAt.Equal(now.Add(48*time.Hour)))
	require.Error(t, ClaimRegistrationConfirmation(session, primitive.NilObjectID, now))

	// Two simultaneous claims must have one winner at the database boundary.
	raceID := primitive.NewObjectID()
	results := make(chan error, 2)
	var wg sync.WaitGroup
	for i := 0; i < 2; i++ {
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
		if err == nil { winners++ }
	}
	require.Equal(t, 1, winners)
}
