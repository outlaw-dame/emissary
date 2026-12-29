package sync

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
	"go.mongodb.org/mongo-driver/mongo"
)

// insertTestMerchantAccount writes one raw MerchantAccount document, bypassing the service layer.
func insertTestMerchantAccount(t *testing.T, database *mongo.Database, userID primitive.ObjectID, liveMode bool, createDate int64) primitive.ObjectID {

	t.Helper()

	id := primitive.NewObjectID()

	_, err := database.Collection("MerchantAccount").InsertOne(context.Background(), bson.M{
		"_id":        id,
		"userId":     userID,
		"type":       model.ConnectionProviderStripeConnect,
		"liveMode":   liveMode,
		"createDate": createDate,
		"deleteDate": 0,
	})

	require.NoError(t, err)
	return id
}

// liveMerchantAccountIDs returns the IDs of every MerchantAccount that has not been soft-deleted.
func liveMerchantAccountIDs(t *testing.T, database *mongo.Database) map[primitive.ObjectID]bool {

	t.Helper()

	cursor, err := database.Collection("MerchantAccount").Find(context.Background(), bson.M{"deleteDate": 0})
	require.NoError(t, err)

	rows := make([]struct {
		ID primitive.ObjectID `bson:"_id"`
	}, 0)
	require.NoError(t, cursor.All(context.Background(), &rows))

	result := make(map[primitive.ObjectID]bool, len(rows))
	for _, row := range rows {
		result[row.ID] = true
	}

	return result
}

func hasMerchantAccountIndex(t *testing.T, database *mongo.Database) bool {

	t.Helper()

	found, err := indexExists(context.Background(), database.Collection("MerchantAccount"), merchantAccountUniqueIndex)
	require.NoError(t, err)
	return found
}

// With no references, the oldest duplicate survives and the rest are soft-deleted. Different
// users and the other mode are left alone, and the unique index then builds and holds.
func TestMerchantAccount_KeepsTheOldestAndBuildsTheIndex(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	alice := primitive.NewObjectID()
	bob := primitive.NewObjectID()

	oldest := insertTestMerchantAccount(t, database, alice, true, 100)
	newer := insertTestMerchantAccount(t, database, alice, true, 200)
	newest := insertTestMerchantAccount(t, database, alice, true, 300)
	testMode := insertTestMerchantAccount(t, database, alice, false, 150)
	bobs := insertTestMerchantAccount(t, database, bob, true, 120)

	require.NoError(t, MerchantAccount(ctx, database))

	live := liveMerchantAccountIDs(t, database)
	require.True(t, live[oldest])
	require.False(t, live[newer])
	require.False(t, live[newest])
	require.True(t, live[testMode], "test mode is a separate account")
	require.True(t, live[bobs], "another user is untouched")
	require.True(t, hasMerchantAccountIndex(t, database))

	// The index now refuses a second live account, but allows one once the first is deleted
	_, err := database.Collection("MerchantAccount").InsertOne(ctx, bson.M{
		"_id": primitive.NewObjectID(), "userId": alice, "type": model.ConnectionProviderStripeConnect, "liveMode": true, "deleteDate": 0,
	})
	require.True(t, mongo.IsDuplicateKeyError(err), "%v", err)

	// Other account types are not limited
	for range 2 {
		_, err = database.Collection("MerchantAccount").InsertOne(ctx, bson.M{
			"_id": primitive.NewObjectID(), "userId": alice, "type": "OTHER", "liveMode": true, "deleteDate": 0,
		})
		require.NoError(t, err)
	}
}

// A duplicate that a Product points at is never removed, even when it is the newest.
func TestMerchantAccount_KeepsTheReferencedDuplicate(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	alice := primitive.NewObjectID()
	oldest := insertTestMerchantAccount(t, database, alice, true, 100)
	used := insertTestMerchantAccount(t, database, alice, true, 300)

	_, err := database.Collection("Product").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "merchantAccountId": used, "deleteDate": 0})
	require.NoError(t, err)

	require.NoError(t, MerchantAccount(ctx, database))

	live := liveMerchantAccountIDs(t, database)
	require.True(t, live[used])
	require.False(t, live[oldest])
	require.True(t, hasMerchantAccountIndex(t, database))
}

// When two duplicates are both in use, neither is removed and the unique index is skipped
// instead of failing to build. Unused extras are still cleaned up.
func TestMerchantAccount_SkipsTheIndexWhenAllDuplicatesAreInUse(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	alice := primitive.NewObjectID()
	first := insertTestMerchantAccount(t, database, alice, true, 100)
	second := insertTestMerchantAccount(t, database, alice, true, 200)
	unused := insertTestMerchantAccount(t, database, alice, true, 300)

	_, err := database.Collection("Product").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "merchantAccountId": first, "deleteDate": 0})
	require.NoError(t, err)
	_, err = database.Collection("Privilege").InsertOne(ctx, bson.M{"_id": primitive.NewObjectID(), "merchantAccountId": second, "deleteDate": 0})
	require.NoError(t, err)

	require.NoError(t, MerchantAccount(ctx, database))

	live := liveMerchantAccountIDs(t, database)
	require.True(t, live[first])
	require.True(t, live[second])
	require.False(t, live[unused])
	require.False(t, hasMerchantAccountIndex(t, database), "the index cannot build over two live duplicates")

	// The same run twice is harmless
	require.NoError(t, MerchantAccount(ctx, database))
	require.Len(t, liveMerchantAccountIDs(t, database), 2)
}

// setTestStripeAccount records the Stripe account that a user finished onboarding with
func setTestStripeAccount(t *testing.T, database *mongo.Database, id primitive.ObjectID, stripeAccountID string) {
	t.Helper()
	_, err := database.Collection("MerchantAccount").UpdateByID(context.Background(), id, bson.M{"$set": bson.M{"plaintext": bson.M{"accountId": stripeAccountID}}})
	require.NoError(t, err)
}

// When nothing is referenced, the account that was onboarded with Stripe survives even though an
// older empty row exists. Keeping the oldest would hide the user's real account.
func TestMerchantAccount_KeepsTheOnboardedAccountOverTheOldest(t *testing.T) {

	database := newResponseTestDatabase(t)
	ctx := context.Background()

	alice := primitive.NewObjectID()
	empty := insertTestMerchantAccount(t, database, alice, true, 100)
	onboarded := insertTestMerchantAccount(t, database, alice, true, 200)
	newerEmpty := insertTestMerchantAccount(t, database, alice, true, 300)
	setTestStripeAccount(t, database, onboarded, "acct_real")

	require.NoError(t, MerchantAccount(ctx, database))

	live := liveMerchantAccountIDs(t, database)
	require.True(t, live[onboarded])
	require.False(t, live[empty])
	require.False(t, live[newerEmpty])
	require.True(t, hasMerchantAccountIndex(t, database))
}

// With several onboarded rows the newest wins, and a blank accountId does not count as onboarded
func TestMerchantAccount_PrefersTheNewestOnboardedAccount(t *testing.T) {

	database := newResponseTestDatabase(t)

	alice := primitive.NewObjectID()
	older := insertTestMerchantAccount(t, database, alice, true, 100)
	newer := insertTestMerchantAccount(t, database, alice, true, 200)
	blank := insertTestMerchantAccount(t, database, alice, true, 300)
	setTestStripeAccount(t, database, older, "acct_old")
	setTestStripeAccount(t, database, newer, "acct_new")
	setTestStripeAccount(t, database, blank, "")

	require.NoError(t, MerchantAccount(context.Background(), database))

	live := liveMerchantAccountIDs(t, database)
	require.Len(t, live, 1)
	require.True(t, live[newer])
}

// A referenced account still beats an onboarded one
func TestMerchantAccount_ReferencedBeatsOnboarded(t *testing.T) {

	database := newResponseTestDatabase(t)

	alice := primitive.NewObjectID()
	used := insertTestMerchantAccount(t, database, alice, true, 100)
	onboarded := insertTestMerchantAccount(t, database, alice, true, 200)
	setTestStripeAccount(t, database, onboarded, "acct_x")

	_, err := database.Collection("Product").InsertOne(context.Background(), bson.M{"_id": primitive.NewObjectID(), "merchantAccountId": used, "deleteDate": 0})
	require.NoError(t, err)

	require.NoError(t, MerchantAccount(context.Background(), database))

	live := liveMerchantAccountIDs(t, database)
	require.True(t, live[used])
	require.False(t, live[onboarded])
}
