package consumer_test

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/consumer"
	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestSavedCollectionIndex_SwitchOffStillTakesBackPostsOfAccountsNoLongerFeatured turns the reader off while
// copies are stored.  The Index task reads nothing and queues nothing, but still takes the posts of an account
// the Collection no longer features off the feeds of the Users who saved it, and keeps the posts of the account
// it does feature.  Removing the switch-off reconcile from Index makes this fail.
func TestSavedCollectionIndex_SwitchOffStillTakesBackPostsOfAccountsNoLongerFeatured(t *testing.T) {

	test := newFactoryTest(t)
	test.setReaderSwitch("off")

	owner, _ := test.user("paper", model.AccountTypeWriter)
	saverOne, _ := test.user("one", model.AccountTypeStandard)
	saverTwo, _ := test.user("two", model.AccountTypeStandard)
	notASaver, _ := test.user("three", model.AccountTypeStandard)
	test.save(saverOne, owner)
	test.save(saverTwo, owner)

	const (
		alice = "https://remote.example/users/alice" // still featured
		bob   = "https://remote.example/users/bob"   // dropped off the list
	)

	test.feature(owner, alice)

	for _, user := range []primitive.ObjectID{saverOne, saverTwo, notASaver} {
		test.post(user, bob+"/posts/1", bob, owner.Hex())
		test.post(user, alice+"/posts/1", alice, owner.Hex())
	}

	// Run it twice: the first removes, the second finds nothing, and neither reads a remote account
	for range 2 {
		result := consumer.SavedCollectionIndex(test.domain, nil)
		require.NoError(t, result.Error)
	}

	require.Equal(t, []string{alice + "/posts/1"}, test.live(saverOne))
	require.Equal(t, []string{alice + "/posts/1"}, test.live(saverTwo))
	require.Len(t, test.live(notASaver), 2, "a User who never saved the Collection is not touched")

	members, err := test.database.Collection("CollectionMember").CountDocuments(context.Background(), bson.M{})
	require.NoError(t, err)
	require.Zero(t, members, "the switch is off, so no account was set up to be read")
}

// TestSavedCollectionIndex_SwitchOffWithNothingStoredChangesNothing has the switch off and no post a Collection
// brought: the task succeeds and writes nothing
func TestSavedCollectionIndex_SwitchOffWithNothingStoredChangesNothing(t *testing.T) {

	test := newFactoryTest(t)
	test.setReaderSwitch("off")

	owner, _ := test.user("paper", model.AccountTypeWriter)
	saver, _ := test.user("one", model.AccountTypeStandard)
	test.save(saver, owner)
	test.feature(owner, "https://remote.example/users/alice")
	test.post(saver, "https://remote.example/users/alice/posts/followed", "https://remote.example/users/alice")

	result := consumer.SavedCollectionIndex(test.domain, nil)
	require.NoError(t, result.Error)

	require.Equal(t, []string{"https://remote.example/users/alice/posts/followed"}, test.live(saver))

	members, err := test.database.Collection("CollectionMember").CountDocuments(context.Background(), bson.M{})
	require.NoError(t, err)
	require.Zero(t, members)
}

// TestSavedCollectionIndex_RunsByDefault leaves the switch alone, so the domain has no setting, and checks that a
// saved Collection is picked up and that a server with no saves writes nothing
func TestSavedCollectionIndex_RunsByDefault(t *testing.T) {

	test := newFactoryTest(t)
	members := func() int64 {
		count, err := test.database.Collection("CollectionMember").CountDocuments(context.Background(), bson.M{})
		require.NoError(t, err)
		return count
	}

	// Nobody saved anything: nothing happens
	result := consumer.SavedCollectionIndex(test.domain, nil)
	require.NoError(t, result.Error)
	require.Zero(t, members())

	owner, _ := test.user("paper", model.AccountTypeWriter)
	saver, _ := test.user("one", model.AccountTypeStandard)
	test.save(saver, owner)
	test.feature(owner, "https://remote.example/users/alice")

	// With a save, the account gets its row
	result = consumer.SavedCollectionIndex(test.domain, nil)
	require.NoError(t, result.Error)
	require.EqualValues(t, 1, members())
}
