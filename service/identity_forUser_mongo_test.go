package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestIdentity_LoadForUser checks the one lookup that sign-in and checkout share: a User gets the
// Identity holding their email address, and a User with no email address gets none, never a guest
// Identity that also has no email address.
func TestIdentity_LoadForUser(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	ctx := context.Background()
	identities := database.Collection("Identity")

	emailIdentityID := primitive.NewObjectID()
	activityPubIdentityID := primitive.NewObjectID()

	_, err := identities.InsertMany(ctx, []any{
		bson.M{"_id": emailIdentityID, "emailAddress": "reader@example.com", "activityPubActor": "", "deleteDate": 0},
		bson.M{"_id": activityPubIdentityID, "emailAddress": "", "activityPubActor": "https://elsewhere.example/@guest", "deleteDate": 0},
	})
	require.NoError(t, err)

	identityService := &Identity{}

	t.Run("A User gets the Identity holding their email address", func(t *testing.T) {
		user := model.NewUser()
		user.EmailAddress = "reader@example.com"

		identity := model.NewIdentity()
		require.NoError(t, identityService.LoadForUser(session, &user, &identity))
		require.Equal(t, emailIdentityID, identity.IdentityID)
	})

	t.Run("A User with no email address gets no Identity", func(t *testing.T) {
		user := model.NewUser()
		user.EmailAddress = ""

		identity := model.NewIdentity()
		err := identityService.LoadForUser(session, &user, &identity)
		require.True(t, derp.IsNotFound(err), "an empty address must not match the ActivityPub guest: %v", err)
		require.NotEqual(t, activityPubIdentityID, identity.IdentityID)
	})

	t.Run("A User whose email has no Identity gets none", func(t *testing.T) {
		user := model.NewUser()
		user.EmailAddress = "nobody@example.com"

		identity := model.NewIdentity()
		require.True(t, derp.IsNotFound(identityService.LoadForUser(session, &user, &identity)))
	})
}
