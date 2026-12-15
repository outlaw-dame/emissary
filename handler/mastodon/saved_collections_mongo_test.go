package mastodon

import (
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// newPublication saves a local, public publication.  Only a publication can keep a Recommends list or be on one.
func (test followTestServer) newPublication(t *testing.T, username string, discoverable bool) model.User {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	user := model.NewUser()
	user.Username = username
	user.DisplayName = username
	user.EmailAddress = username + "@example.test"
	user.AccountType = model.AccountTypeOrganization
	user.IsPublic = true
	user.IsIndexable = true
	user.IsDiscoverable = discoverable
	require.NoError(t, test.domain.User().Save(session, &user, "test"))

	return user
}

// recommend puts a member on the owner's list.  With consent, the row federates as a FeaturedItem.
func (test followTestServer) recommend(t *testing.T, owner model.User, member model.User, consented bool) {

	t.Helper()

	session, cancel, err := test.domain.Session(10 * time.Second)
	require.NoError(t, err)
	defer cancel()

	row := model.NewRecommendation()
	row.UserID = owner.UserID
	row.ActorID = member.ProfileURL
	row.CreateDate = time.Now().UnixMilli()

	if consented {
		row.FeatureState = model.FeatureStateAuthorized
		row.FeatureAuthorization = "https://localhost/authorizations/" + row.RecommendationID.Hex()
	}

	require.NoError(t, session.Collection("Recommendation").Save(&row, "test"))
}

// TestViewCollection_Rules runs the one rule that saving and listing share, against a real domain
func TestViewCollection_Rules(t *testing.T) {

	test := newFollowTestServer(t)

	session, cancel, err := test.domain.Session(30 * time.Second)
	require.NoError(t, err)
	defer cancel()

	viewer := test.newUser(t, "viewer")
	owner := test.newPublication(t, "curator", true)
	member := test.newPublication(t, "firstmember", true)

	view := func(auth model.Authorization, id string) collectionAccess {
		viewer, err := loadViewer(test.domain, session, auth)
		require.NoError(t, err)
		_, access, err := viewCollection(test.domain, session, auth, &viewer, id, false)
		require.NoError(t, err)
		return access
	}

	// A list with no consented member federates nothing, so it cannot be saved
	test.recommend(t, owner, member, false)
	require.Equal(t, collectionMissing, view(viewer, owner.UserID.Hex()))

	// An ID that names nobody is missing, not an error
	require.Equal(t, collectionMissing, view(viewer, primitive.NewObjectID().Hex()))

	// A member's consent makes the list visible
	second := test.newPublication(t, "secondmember", true)
	test.recommend(t, owner, second, true)

	viewerUser, err := loadViewer(test.domain, session, viewer)
	require.NoError(t, err)
	entity, access, err := viewCollection(test.domain, session, viewer, &viewerUser, owner.UserID.Hex(), false)
	require.NoError(t, err)
	require.Equal(t, collectionViewable, access)
	require.Equal(t, owner.UserID.Hex(), entity.ID)
	require.Equal(t, 1, entity.ItemCount, "only the consented member is listed")

	// A name that is not the owner's canonical id (here, the owner's profile URL) is not a Collection id
	require.Equal(t, collectionMissing, view(viewer, owner.ProfileURL))

	// An undiscoverable owner's list is seen by nobody but the owner
	hidden := test.newPublication(t, "quietcurator", false)
	test.recommend(t, hidden, second, true)
	require.Equal(t, collectionMissing, view(viewer, hidden.UserID.Hex()))
	require.Equal(t, collectionViewable, view(model.Authorization{UserID: hidden.UserID}, hidden.UserID.Hex()))

	// An owner who blocks the viewer refuses them
	rule := model.NewRule()
	rule.UserID = owner.UserID
	rule.Action = model.RuleActionBlock
	rule.Type = model.RuleTypeActor

	rule.Trigger = viewerUser.ActivityPubURL()
	rule.MatchKey = model.ActorMatchKeys(rule.Trigger)[0]

	// Written directly: Rule.Save resolves the actor's address over the network
	require.NoError(t, session.Collection("Rule").Save(&rule, "test"))

	require.Equal(t, collectionBlocked, view(viewer, owner.UserID.Hex()))

	// Another viewer is not affected by that block
	other := test.newUser(t, "other")
	require.Equal(t, collectionViewable, view(other, owner.UserID.Hex()))
}

// TestSavedCollections_PerUser proves a save belongs to the User who made it: another User cannot see it in
// their list, and their unsave leaves it alone
func TestSavedCollections_PerUser(t *testing.T) {

	test := newFollowTestServer(t)

	session, cancel, err := test.domain.Session(30 * time.Second)
	require.NoError(t, err)
	defer cancel()

	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")
	collectionID := primitive.NewObjectID().Hex()

	saved, created, err := test.domain.SavedCollection().Save(session, alice.UserID, collectionID)
	require.NoError(t, err)
	require.True(t, created)
	require.Equal(t, alice.UserID, saved.UserID)

	// Bob's list is empty, and his unsave removes nothing of Alice's
	rows, _, err := test.domain.SavedCollection().QueryPage(session, bob.UserID, primitive.NilObjectID, 20)
	require.NoError(t, err)
	require.Empty(t, rows)

	require.NoError(t, test.domain.SavedCollection().Unsave(session, bob.UserID, collectionID))

	_, found, err := test.domain.SavedCollection().Find(session, alice.UserID, collectionID)
	require.NoError(t, err)
	require.True(t, found)

	// Bob saving the same Collection makes his own row, and the count sees both
	_, _, err = test.domain.SavedCollection().Save(session, bob.UserID, collectionID)
	require.NoError(t, err)

	counts, err := test.domain.SavedCollection().Counts(session, []string{collectionID})
	require.NoError(t, err)
	require.Equal(t, 2, counts[collectionID])

	// Alice's unsave removes hers only
	require.NoError(t, test.domain.SavedCollection().Unsave(session, alice.UserID, collectionID))

	_, found, err = test.domain.SavedCollection().Find(session, bob.UserID, collectionID)
	require.NoError(t, err)
	require.True(t, found)
}

// TestSavedCollections_SavedAmong checks the batch lookup answers only for the named User's own saves
func TestSavedCollections_SavedAmong(t *testing.T) {

	test := newFollowTestServer(t)

	session, cancel, err := test.domain.Session(30 * time.Second)
	require.NoError(t, err)
	defer cancel()

	alice := test.newUser(t, "alice")
	bob := test.newUser(t, "bob")
	mine, theirs, neither := primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex(), primitive.NewObjectID().Hex()

	_, _, err = test.domain.SavedCollection().Save(session, alice.UserID, mine)
	require.NoError(t, err)
	_, _, err = test.domain.SavedCollection().Save(session, bob.UserID, theirs)
	require.NoError(t, err)

	found, err := test.domain.SavedCollection().SavedAmong(session, alice.UserID, []string{mine, theirs, neither, "not-an-id"})
	require.NoError(t, err)
	require.Equal(t, map[string]bool{mine: true}, found)

	found, err = test.domain.SavedCollection().SavedAmong(session, alice.UserID, nil)
	require.NoError(t, err)
	require.Empty(t, found)

	found, err = test.domain.SavedCollection().SavedAmong(session, primitive.NilObjectID, []string{mine})
	require.NoError(t, err)
	require.Empty(t, found)
}

// TestViewCollection_OwnerMoved shows that a publication that moved away no longer has a Collection to view or
// save.  The new account's address is not a Collection id either, so the old Collection is never reached through it.
func TestViewCollection_OwnerMoved(t *testing.T) {

	test := newFollowTestServer(t)

	session, cancel, err := test.domain.Session(30 * time.Second)
	require.NoError(t, err)
	defer cancel()

	viewer := test.newUser(t, "viewer")
	owner := test.newPublication(t, "curator", true)
	member := test.newPublication(t, "firstmember", true)
	test.recommend(t, owner, member, true)

	view := func(id string) collectionAccess {
		viewer, err := loadViewer(test.domain, session, viewer)
		require.NoError(t, err)
		_, access, err := viewCollection(test.domain, session, model.Authorization{}, &viewer, id, false)
		require.NoError(t, err)
		return access
	}

	require.Equal(t, collectionViewable, view(owner.UserID.Hex()))

	// The owner moves.  Written directly, the way a completed move leaves the User.
	newActor := "https://elsewhere.example/@curator"
	owner.MovedTo = newActor
	require.NoError(t, session.Collection("User").Save(&owner, "test"))

	require.Equal(t, collectionMissing, view(owner.UserID.Hex()))
	require.Equal(t, collectionMissing, view(newActor), "the new account's address names no Collection")

	_, items, found, err := loadRecommendsCollection(test.domain, session, owner.UserID.Hex())
	require.NoError(t, err)
	require.False(t, found)
	require.Empty(t, items)
}
