package queries

import (
	"context"
	"sync"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	mongodb "github.com/benpate/data-mongo"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// These tests run against a real MongoDB (the local replica set), because the one-open-period rule
// is enforced by a unique partial index.  They skip when none is reachable.

func newPurchase(identityID primitive.ObjectID, email string) model.Privilege {
	privilege := model.NewPrivilege()
	privilege.UserID = primitive.NewObjectID()
	privilege.IdentityID = identityID
	privilege.CircleID = primitive.NewObjectID()
	privilege.ProductID = primitive.NewObjectID()
	privilege.IdentifierType = model.IdentifierTypeEmail
	privilege.IdentifierValue = email
	privilege.RemotePurchaseID = "sub_" + privilege.PrivilegeID.Hex()
	return privilege
}

// TestPrivilegePeriod_OpenKeepsStartAndGrowsGrants: re-opening refreshes the period without
// moving its start, and a Circle removed from the purchase is still granted by the period
func TestPrivilegePeriod_OpenKeepsStartAndGrowsGrants(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.PrivilegePeriod(context.Background(), database))
	session := mongodb.NewSession(database)
	ctx := context.Background()

	privilege := newPurchase(primitive.NewObjectID(), "reader@example.com")
	originalCircle := privilege.CircleID

	require.NoError(t, OpenPrivilegePeriod(ctx, session, &privilege, 1000))

	privilege.CircleID = primitive.NilObjectID
	require.NoError(t, OpenPrivilegePeriod(ctx, session, &privilege, 5000))

	var periods []model.PrivilegePeriod
	cursor, err := database.Collection(PrivilegePeriodCollection).Find(ctx, bson.M{"privilegeId": privilege.PrivilegeID})
	require.NoError(t, err)
	require.NoError(t, cursor.All(ctx, &periods))

	require.Len(t, periods, 1)
	require.Equal(t, int64(1000), periods[0].StartDate)
	require.Zero(t, periods[0].EndDate)
	require.True(t, periods[0].Grant(originalCircle))
	require.True(t, periods[0].Grant(privilege.ProductID))
}

// TestPrivilegePeriod_ConcurrentOpensMakeOnePeriod is two servers saving the same Privilege at once
func TestPrivilegePeriod_ConcurrentOpensMakeOnePeriod(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.PrivilegePeriod(context.Background(), database))
	privilege := newPurchase(primitive.NewObjectID(), "race@example.com")

	const writers = 16
	var waitGroup sync.WaitGroup
	errs := make(chan error, writers)

	for writer := 0; writer < writers; writer++ {
		waitGroup.Add(1)
		go func() {
			defer waitGroup.Done()
			session := mongodb.NewSession(database)
			copy := privilege
			if err := OpenPrivilegePeriod(context.Background(), session, &copy, 1000); err != nil {
				errs <- err
			}
		}()
	}

	waitGroup.Wait()
	close(errs)

	for err := range errs {
		require.NoError(t, err)
	}

	count, err := database.Collection(PrivilegePeriodCollection).CountDocuments(context.Background(), bson.M{"privilegeId": privilege.PrivilegeID})
	require.NoError(t, err)
	require.Equal(t, int64(1), count)
}

// TestPrivilegePeriod_CloseAndQueryEnded: a closed period is found by IdentityID or by identifier,
// open periods are not returned, and resubscribing opens a second period
func TestPrivilegePeriod_CloseAndQueryEnded(t *testing.T) {

	database := newWatchTestDatabase(t)
	require.NoError(t, indexsync.PrivilegePeriod(context.Background(), database))
	session := mongodb.NewSession(database)
	ctx := context.Background()

	identityID := primitive.NewObjectID()
	privilege := newPurchase(identityID, "lapsed@example.com")

	require.NoError(t, OpenPrivilegePeriod(ctx, session, &privilege, 1000))

	// Still open: nothing has ended
	identity := model.NewIdentity()
	identity.IdentityID = identityID
	ended, err := QueryEndedPrivilegePeriods(ctx, session, &identity)
	require.NoError(t, err)
	require.Empty(t, ended)

	require.NoError(t, ClosePrivilegePeriod(ctx, session, privilege.PrivilegeID, 2000))
	require.NoError(t, ClosePrivilegePeriod(ctx, session, privilege.PrivilegeID, 9999), "closing twice changes nothing")
	require.Error(t, ClosePrivilegePeriod(ctx, session, privilege.PrivilegeID, 0))

	ended, err = QueryEndedPrivilegePeriods(ctx, session, &identity)
	require.NoError(t, err)
	require.Len(t, ended, 1)
	require.Equal(t, int64(2000), ended[0].EndDate)

	// Found by email alone, as for a purchase made before the Identity existed
	byEmail := model.NewIdentity()
	byEmail.EmailAddress = "lapsed@example.com"
	ended, err = QueryEndedPrivilegePeriods(ctx, session, &byEmail)
	require.NoError(t, err)
	require.Len(t, ended, 1)

	// Nobody else
	stranger := model.NewIdentity()
	stranger.IdentityID = primitive.NewObjectID()
	stranger.EmailAddress = "someone@example.com"
	ended, err = QueryEndedPrivilegePeriods(ctx, session, &stranger)
	require.NoError(t, err)
	require.Empty(t, ended)

	// An empty Identity matches nothing, rather than every blank identifier
	ended, err = QueryEndedPrivilegePeriods(ctx, session, &model.Identity{})
	require.NoError(t, err)
	require.Empty(t, ended)

	// Resubscribing opens a new period beside the closed one
	require.NoError(t, OpenPrivilegePeriod(ctx, session, &privilege, 3000))
	count, err := database.Collection(PrivilegePeriodCollection).CountDocuments(ctx, bson.M{"privilegeId": privilege.PrivilegeID})
	require.NoError(t, err)
	require.Equal(t, int64(2), count)
}
