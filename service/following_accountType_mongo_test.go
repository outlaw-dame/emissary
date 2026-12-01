package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestFollowing_PublicationIDs combines every signal that sends an account's posts to Subscriptions:
// a declared type, the User's Subscribe, long-form Articles, and a subscription held on this server.
func TestFollowing_PublicationIDs(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	ctx := context.Background()

	service := &Following{userService: &User{}, privilegeService: &Privilege{}, circleService: &Circle{}}

	reader := model.NewUser()
	reader.EmailAddress = "Reader@Example.test" // checkout kept the address in another case
	reader.ProfileURL = "https://example.test/@reader"

	// A creator on this server who declares nothing, and whom the reader pays by email
	creator := model.NewUser()
	creator.ProfileURL = "https://example.test/@creator"
	creator.CreateDate = 1
	_, err := database.Collection("User").InsertOne(ctx, creator)
	require.NoError(t, err)

	privilege := model.NewPrivilege()
	privilege.UserID = creator.UserID
	privilege.IdentifierType = model.IdentifierTypeEmail
	privilege.IdentifierValue = "READER@example.TEST" // and the buyer typed it in yet another
	privilege.RemotePurchaseID = "purchase_1"
	privilege.CreateDate = 1
	_, err = database.Collection("Privilege").InsertOne(ctx, privilege)
	require.NoError(t, err)

	// Two more creators here: one whose free tier (a featured Circle) the reader joined, and one who put
	// the reader in a private Circle of their own
	newCreator := func(username string) model.User {
		user := model.NewUser()
		user.ProfileURL = "https://example.test/@" + username
		user.CreateDate = 1
		_, insertErr := database.Collection("User").InsertOne(ctx, user)
		require.NoError(t, insertErr)
		return user
	}

	inCircle := func(owner model.User, featured bool) {
		circle := model.NewCircle()
		circle.UserID = owner.UserID
		circle.Name = "Tier"
		circle.IsFeatured = featured
		circle.CreateDate = 1
		_, insertErr := database.Collection("Circle").InsertOne(ctx, circle)
		require.NoError(t, insertErr)

		membership := model.NewPrivilege()
		membership.UserID = owner.UserID
		membership.CircleID = circle.CircleID
		membership.IdentifierType = model.IdentifierTypeActivityPub
		membership.IdentifierValue = reader.ProfileURL
		membership.CreateDate = 1
		_, insertErr = database.Collection("Privilege").InsertOne(ctx, membership)
		require.NoError(t, insertErr)
	}

	freeTier := newCreator("freetier")
	friend := newCreator("friend")
	inCircle(freeTier, true)
	inCircle(friend, false)

	insert := func(change func(*model.Following)) primitive.ObjectID {
		following := model.NewFollowing()
		following.UserID = reader.UserID
		following.ProfileURL = "https://remote.example/" + following.FollowingID.Hex()
		following.CreateDate = 1
		change(&following)
		_, insertErr := database.Collection("Following").InsertOne(ctx, following)
		require.NoError(t, insertErr)
		return following.FollowingID
	}

	plain := insert(func(*model.Following) {})
	writer := insert(func(f *model.Following) { f.AccountType = model.AccountTypeWriter })
	subscribed := insert(func(f *model.Following) { f.Relation = model.FollowingRelationSubscribe })
	articles := insert(func(f *model.Following) { f.HasArticles = true })
	bot := insert(func(f *model.Following) { f.AccountType = model.AccountTypeCreator; f.IsBot = true })
	paid := insert(func(f *model.Following) { f.ProfileURL = creator.ProfileURL })
	free := insert(func(f *model.Following) { f.ProfileURL = freeTier.ProfileURL })
	private := insert(func(f *model.Following) { f.ProfileURL = friend.ProfileURL })

	// Another reader's follow of the same writer is not this reader's
	insert(func(f *model.Following) { f.UserID = primitive.NewObjectID(); f.AccountType = model.AccountTypeWriter })

	result, err := service.PublicationIDs(session, &reader)
	require.NoError(t, err)

	require.Equal(t, map[primitive.ObjectID]bool{writer: true, subscribed: true, articles: true, paid: true, free: true}, result)
	require.False(t, result[plain])
	require.False(t, result[private], "a private Circle the creator chose is not the reader's subscription")
	require.False(t, result[bot])

	// The subscription ends: the creator's posts go back to For You
	_, err = database.Collection("Privilege").UpdateOne(ctx, bson.M{"_id": privilege.PrivilegeID}, bson.M{"$set": bson.M{"deleteDate": 1}})
	require.NoError(t, err)

	result, err = service.PublicationIDs(session, &reader)
	require.NoError(t, err)
	require.False(t, result[paid])
}

// TestFollowing_ClassificationWrites covers the two narrow writes: the account type a poll refreshes,
// and the long-form flag, which an Article of the account's own sets and a boost does not
func TestFollowing_ClassificationWrites(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	ctx := context.Background()

	service := &Following{}

	following := model.NewFollowing()
	following.UserID = primitive.NewObjectID()
	following.CreateDate = 1
	_, err := database.Collection("Following").InsertOne(ctx, following)
	require.NoError(t, err)

	stored := func() model.Following {
		result := model.NewFollowing()
		require.NoError(t, database.Collection("Following").FindOne(ctx, bson.M{"_id": following.FollowingID}).Decode(&result))
		return result
	}

	// The account becomes an automated organization
	actor := streams.NewDocument(mapof.Any{vocab.PropertyType: vocab.ActorTypeService, model.AccountTypeProperty: model.AccountTypeOrganization})
	require.NoError(t, service.RefreshAccountType(session, &following, actor))
	require.Equal(t, model.AccountTypeOrganization, stored().AccountType)
	require.True(t, stored().IsBot)

	// A boosted Article is somebody else's writing
	article := streams.NewDocument(mapof.Any{vocab.PropertyType: vocab.ObjectTypeArticle})
	require.NoError(t, service.noteArticle(session, &following, article, model.OriginTypeAnnounce))
	require.False(t, stored().HasArticles)

	// A Note of its own is not long-form
	note := streams.NewDocument(mapof.Any{vocab.PropertyType: vocab.ObjectTypeNote})
	require.NoError(t, service.noteArticle(session, &following, note, model.OriginTypePrimary))
	require.False(t, stored().HasArticles)

	// An Article of its own is
	require.NoError(t, service.noteArticle(session, &following, article, model.OriginTypePrimary))
	require.True(t, stored().HasArticles)
	require.True(t, following.HasArticles)
}
