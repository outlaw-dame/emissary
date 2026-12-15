package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	indexsync "github.com/EmissarySocial/emissary/queries/sync"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestRecommendation_LocalMemberThatIsNotIndexable follows one local member through every way a list is read
// while they turn search indexing off and back on.  A member who does not let search engines index them is not
// listed: the owner still sees the row, with the reason, and nobody else sees it through the viewer's list, the
// Collection that federates, the members a saved Collection carries, or the featured items.  Each read is made
// when asked, so the row goes and returns the moment the setting changes.  A member who is indexable is
// unaffected throughout.
func TestRecommendation_LocalMemberThatIsNotIndexable(t *testing.T) {

	database := newDomainTestDatabase(t)
	require.NoError(t, indexsync.SavedCollection(context.Background(), database))

	userService := &User{}
	recommendation := &Recommendation{userService: userService, remoteProfileService: &RemoteProfile{}, host: "https://local.example"}
	saved := &SavedCollection{userService: userService, recommendationService: recommendation}

	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const (
		steady = "https://local.example/@steady"
		quiet  = "https://local.example/@quiet"
	)

	paper := fixture.owner("paper", nil)
	fixture.owner("steady", bson.M{"isIndexable": true})
	fixture.owner("quiet", bson.M{"isIndexable": false})

	fixture.member(paper, steady, model.FeatureStateAuthorized, bson.M{"rank": 1})
	fixture.member(paper, quiet, model.FeatureStateAuthorized, bson.M{"rank": 2})
	fixture.save(primitive.NewObjectID(), paper)

	owner := model.NewUser()
	owner.UserID = paper
	owner.ProfileURL = "https://local.example/@paper"
	owner.AccountType = model.AccountTypeWriter
	owner.IsPublic = true

	setIndexable := func(username string, value bool) {
		_, err := database.Collection("User").UpdateOne(context.Background(), bson.M{"username": username}, bson.M{"$set": bson.M{"isIndexable": value}})
		require.NoError(t, err)
	}

	// listed returns the actors each way of reading the list shows
	type listed struct {
		owner      []string
		others     []string
		authorized []string
		featured   []string
		carried    []string
	}

	read := func() listed {

		var result listed

		ownerView, err := recommendation.QueryVisible(session, paper, true)
		require.NoError(t, err)

		for _, item := range ownerView {
			result.owner = append(result.owner, item.ActorID)
		}

		othersView, err := recommendation.QueryVisible(session, paper, false)
		require.NoError(t, err)

		for _, item := range othersView {
			result.others = append(result.others, item.ActorID)
		}

		members, found, err := recommendation.AuthorizedMembers(session, &owner)
		require.NoError(t, err)
		require.True(t, found)

		for _, item := range members {
			result.authorized = append(result.authorized, item.ActorID)
		}

		items, err := recommendation.FeaturedItems(session, &owner)
		require.NoError(t, err)

		for _, item := range items {
			result.featured = append(result.featured, item.FeaturedObject)
		}

		carried, err := saved.MemberActors(session)
		require.NoError(t, err)

		for _, member := range carried {
			result.carried = append(result.carried, member.ActorID)
		}

		return result
	}

	// Not indexable: the owner sees both rows, everyone else sees one, and the same one every way
	before := read()
	require.Equal(t, []string{steady, quiet}, before.owner)
	require.Equal(t, []string{steady}, before.others)
	require.Equal(t, []string{steady}, before.authorized)
	require.Equal(t, []string{steady}, before.featured)
	require.Equal(t, []string{steady}, before.carried)

	// The owner is told why the row is hidden, and is not told so for the one that shows
	ownerView, err := recommendation.QueryVisible(session, paper, true)
	require.NoError(t, err)
	require.Equal(t, "", ownerView[0].HiddenReason())
	require.True(t, ownerView[1].IsNotIndexable)
	require.Contains(t, ownerView[1].HiddenReason(), "not included in search engines")

	// Turned on: the row comes back everywhere at once
	setIndexable("quiet", true)
	after := read()
	require.Equal(t, []string{steady, quiet}, after.owner)
	require.Equal(t, []string{steady, quiet}, after.others)
	require.Equal(t, []string{steady, quiet}, after.authorized)
	require.Equal(t, []string{steady, quiet}, after.featured)
	require.ElementsMatch(t, []string{steady, quiet}, after.carried)

	ownerView, err = recommendation.QueryVisible(session, paper, true)
	require.NoError(t, err)
	require.Equal(t, "", ownerView[1].HiddenReason())

	// Turned off again: it goes again, and the steady member never moved
	setIndexable("quiet", false)
	require.Equal(t, before, read())

	// The other member turning it off hides them too, and the list then carries nobody
	setIndexable("steady", false)
	empty := read()
	require.Equal(t, []string{steady, quiet}, empty.owner)
	require.Empty(t, empty.others)
	require.Empty(t, empty.authorized)
	require.Empty(t, empty.featured)
	require.Empty(t, empty.carried)
}

// TestRecommendation_FeaturingOwners names the owners of the lists that carry an account, and only those whose
// row for it is authorized, because those are the lists whose actor can change when the account's setting does
func TestRecommendation_FeaturingOwners(t *testing.T) {

	database := newDomainTestDatabase(t)
	recommendation := &Recommendation{remoteProfileService: &RemoteProfile{}, host: "https://local.example"}
	fixture := membershipFixture{t: t, database: database}
	session := newStreamTokenSession(t, database)

	const actorID = "https://local.example/@member"

	carrying := fixture.owner("carrying", nil)
	pending := fixture.owner("pending", nil)
	elsewhere := fixture.owner("elsewhere", nil)

	fixture.member(carrying, actorID, model.FeatureStateAuthorized, nil)
	fixture.member(pending, actorID, model.FeatureStatePending, nil)
	fixture.member(elsewhere, "https://local.example/@someoneElse", model.FeatureStateAuthorized, nil)

	owners, err := recommendation.featuringOwners(session, actorID)
	require.NoError(t, err)
	require.Equal(t, []primitive.ObjectID{carrying}, owners)

	owners, err = recommendation.featuringOwners(session, "https://local.example/@nobody")
	require.NoError(t, err)
	require.Empty(t, owners)
}
