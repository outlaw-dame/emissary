package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestOutbox_PaywallBody: an email Follower whose Identity holds a paywall permission gets the whole
// body; a Follower without it, or with no Identity at all, gets nothing (so the email carries the
// preview the activity already has); and no paywall sends nobody the whole body.
func TestOutbox_PaywallBody(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	ctx := context.Background()

	circleID := primitive.NewObjectID()
	streamID := primitive.NewObjectID()

	_, err := database.Collection("Identity").InsertMany(ctx, []any{
		bson.M{"_id": primitive.NewObjectID(), "emailAddress": "subscriber@example.com", "privileges": bson.A{circleID}, "deleteDate": 0},
		bson.M{"_id": primitive.NewObjectID(), "emailAddress": "reader@example.com", "privileges": bson.A{}, "deleteDate": 0},
	})
	require.NoError(t, err)

	_, err = database.Collection("Stream").InsertOne(ctx, bson.M{
		"_id":               streamID,
		"content":           bson.M{"format": "HTML", "raw": "<p>Free</p>", "html": "<p>Free</p>"},
		"contentRestricted": bson.M{"format": "HTML", "raw": "<p>Paid</p>", "html": "<p>Paid</p>"},
		"deleteDate":        0,
	})
	require.NoError(t, err)

	outbox := Outbox{identityService: &Identity{}, streamService: &Stream{}}

	emailFollower := func(address string) *model.Follower {
		follower := model.NewFollower()
		follower.Method = model.FollowerMethodEmail
		follower.Actor.ProfileURL = address
		return &follower
	}

	body := outbox.paywallBody(PaywallDelivery{StreamID: streamID, Permissions: model.Permissions{circleID}})

	require.Equal(t, "<p>Free</p><p>Paid</p>", body(session, emailFollower("subscriber@example.com")))
	require.Empty(t, body(session, emailFollower("reader@example.com")), "no privilege")
	require.Empty(t, body(session, emailFollower("nobody@example.com")), "no Identity")

	// No paywall, or a paywall with no permissions, sends nobody the whole body
	require.Empty(t, outbox.paywallBody(PaywallDelivery{})(session, emailFollower("subscriber@example.com")))
	require.Empty(t, outbox.paywallBody(PaywallDelivery{StreamID: streamID})(session, emailFollower("subscriber@example.com")))

	// Shared with everyone: every email Follower gets the whole body
	open := outbox.paywallBody(PaywallDelivery{StreamID: streamID, Permissions: model.Permissions{model.MagicGroupIDAnonymous}})
	require.Equal(t, "<p>Free</p><p>Paid</p>", open(session, emailFollower("nobody@example.com")))

	// A Stream that cannot be loaded fails closed
	missing := outbox.paywallBody(PaywallDelivery{StreamID: primitive.NewObjectID(), Permissions: model.Permissions{circleID}})
	require.Empty(t, missing(session, emailFollower("subscriber@example.com")))
}
