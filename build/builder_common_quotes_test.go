package build

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// userStore is an in-memory data.Session that holds Users and nothing else.  Its Load matches the "_id"
// predicate against each stored User and ignores "deleteDate" (the service adds it to every query), so a
// test can only find a User by naming that User's ID, which is what the real query does.
type userStore struct {
	data.Session
	users []model.User
}

func (s *userStore) Collection(_ string) data.Collection {
	return userStoreCollection{store: s}
}

type userStoreCollection struct {
	data.Collection
	store *userStore
}

func (c userStoreCollection) Load(criteria exp.Expression, result data.Object, _ ...option.Option) error {

	for _, user := range c.store.users {

		matched := criteria.Match(func(predicate exp.Predicate) bool {
			switch predicate.Field {
			case "deleteDate":
				return true
			case "_id":
				return predicate.Value == user.UserID
			}
			return false
		})

		if matched {
			*(result.(*model.User)) = user
			return nil
		}
	}

	return derp.NotFound("build.userStoreCollection.Load", "User not found")
}

// seed stores a User with the given quote default and returns its ID
func (s *userStore) seed(policy string) primitive.ObjectID {
	user := model.NewUser()
	user.UserID = primitive.NewObjectID()
	user.QuotePolicy = policy
	s.users = append(s.users, user)
	return user.UserID
}

// userServiceFactory is a Factory that answers only User(), which is all OwnerQuotePolicy touches
type userServiceFactory struct {
	Factory
	users *service.User
}

func (f userServiceFactory) User() *service.User {
	return f.users
}

func newQuoteOwnerBuilder(store *userStore, userID primitive.ObjectID) Common {
	return Common{
		_factory:       userServiceFactory{users: &service.User{}},
		_session:       store,
		_authorization: model.Authorization{UserID: userID},
	}
}

// TestCommon_OwnerQuotePolicy checks that the accessor reports the signed-in User's own default,
// and that an unset or unrecognized value reads the way a new post would be stamped: everyone.
func TestCommon_OwnerQuotePolicy(t *testing.T) {

	for stored, expected := range map[string]string{
		"":                         model.QuotePolicyEveryone,
		model.QuotePolicyEveryone:  model.QuotePolicyEveryone,
		model.QuotePolicyFollowers: model.QuotePolicyFollowers,
		model.QuotePolicyNobody:    model.QuotePolicyNobody,
		"bogus":                    model.QuotePolicyEveryone,
	} {
		store := &userStore{}
		userID := store.seed(stored)
		require.Equal(t, expected, newQuoteOwnerBuilder(store, userID).OwnerQuotePolicy(), "stored %q", stored)
	}
}

// TestCommon_OwnerQuotePolicy_OnlyTheSignedInUser seeds two Users with different defaults and
// proves each builder reads only its own.  The accessor takes no User ID, so there is nothing
// a template can pass to read the other one's setting.
func TestCommon_OwnerQuotePolicy_OnlyTheSignedInUser(t *testing.T) {

	store := &userStore{}
	alice := store.seed(model.QuotePolicyNobody)
	bob := store.seed(model.QuotePolicyFollowers)

	require.Equal(t, model.QuotePolicyNobody, newQuoteOwnerBuilder(store, alice).OwnerQuotePolicy())
	require.Equal(t, model.QuotePolicyFollowers, newQuoteOwnerBuilder(store, bob).OwnerQuotePolicy())

	// A User cached on the builder that is not the signed-in one is never used
	other := store.users[1]
	builder := newQuoteOwnerBuilder(store, alice)
	builder._user = &other
	require.Equal(t, model.QuotePolicyNobody, builder.OwnerQuotePolicy())
}

// TestCommon_OwnerQuotePolicy_NoUser checks the cases with nothing to show: a visitor who is not
// signed in (even when a User exists), a guest Identity, and a signed-in ID with no record.
func TestCommon_OwnerQuotePolicy_NoUser(t *testing.T) {

	store := &userStore{}
	store.seed(model.QuotePolicyNobody)

	require.Equal(t, "", newQuoteOwnerBuilder(store, primitive.NilObjectID).OwnerQuotePolicy(), "anonymous")

	guest := newQuoteOwnerBuilder(store, primitive.NilObjectID)
	guest._authorization.IdentityID = primitive.NewObjectID()
	require.Equal(t, "", guest.OwnerQuotePolicy(), "guest identity")

	require.Equal(t, "", newQuoteOwnerBuilder(store, primitive.NewObjectID()).OwnerQuotePolicy(), "unknown user")
}
