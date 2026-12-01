package service

import (
	"context"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/id"
	"github.com/EmissarySocial/emissary/tools/set"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestOutbox_PaywallBody: an email Follower whose Identity holds a permission that reads the restricted body
// gets the whole body, and everyone else gets nothing (so the email carries the preview the activity already
// has).  The permissions are the Stream's as it is when the email is sent, never the ones the publish task
// captured, so a change between publishing and sending is honored.
func TestOutbox_PaywallBody(t *testing.T) {

	database := newDomainTestDatabase(t)
	session := newStreamTokenSession(t, database)
	ctx := context.Background()

	currentCircle := primitive.NewObjectID() // who may read the restricted body now
	oldCircle := primitive.NewObjectID()     // who could when the publish task was queued

	_, err := database.Collection("Identity").InsertMany(ctx, []any{
		bson.M{"_id": primitive.NewObjectID(), "emailAddress": "subscriber@example.com", "privileges": bson.A{currentCircle}, "deleteDate": 0},
		bson.M{"_id": primitive.NewObjectID(), "emailAddress": "former@example.com", "privileges": bson.A{oldCircle}, "deleteDate": 0},
		bson.M{"_id": primitive.NewObjectID(), "emailAddress": "reader@example.com", "privileges": bson.A{}, "deleteDate": 0},
	})
	require.NoError(t, err)

	template := model.NewTemplate("paywalled", nil)
	template.PaywallAction = "view-premium"
	template.Actions["view-premium"] = model.Action{
		AccessList: mapof.Object[sliceof.String]{"published": {"subscriber"}},
	}

	templates := &Template{templates: set.Map[model.Template]{"paywalled": template}}

	insertStream := func(edit func(*model.Stream)) primitive.ObjectID {
		stream := model.NewStream()
		stream.TemplateID = "paywalled"
		stream.StateID = "published"
		stream.Circles["subscriber"] = id.Slice{currentCircle}
		stream.Content = model.Content{Format: model.ContentFormatHTML, Raw: "<p>Free</p>", HTML: "<p>Free</p>"}
		stream.ContentRestricted = model.Content{Format: model.ContentFormatHTML, Raw: "<p>Paid</p>", HTML: "<p>Paid</p>"}
		if edit != nil {
			edit(&stream)
		}
		_, err := database.Collection("Stream").InsertOne(ctx, stream)
		require.NoError(t, err)
		return stream.StreamID
	}

	outbox := Outbox{identityService: &Identity{}, streamService: &Stream{templateService: templates}}

	emailFollower := func(address string) *model.Follower {
		follower := model.NewFollower()
		follower.Method = model.FollowerMethodEmail
		follower.Actor.ProfileURL = address
		return &follower
	}

	// The task captured the old Circle; the Stream now grants the current one
	streamID := insertStream(nil)
	body := outbox.paywallBody(PaywallDelivery{StreamID: streamID, Permissions: model.Permissions{oldCircle}})

	require.Equal(t, "<p>Free</p><p>Paid</p>", body(session, emailFollower("subscriber@example.com")), "holds the current permission")
	require.Empty(t, body(session, emailFollower("former@example.com")), "holds only the permission the task captured")
	require.Empty(t, body(session, emailFollower("reader@example.com")), "no privilege")
	require.Empty(t, body(session, emailFollower("nobody@example.com")), "no Identity")

	// No paywall sends nobody the whole body
	require.Empty(t, outbox.paywallBody(PaywallDelivery{})(session, emailFollower("subscriber@example.com")))

	// A Stream that is no longer published, at sending time, grants nobody
	draftID := insertStream(func(stream *model.Stream) { stream.StateID = "default" })
	require.Empty(t, outbox.paywallBody(PaywallDelivery{StreamID: draftID, Permissions: model.Permissions{currentCircle}})(session, emailFollower("subscriber@example.com")))

	// A Stream shared with everyone: every email Follower gets the whole body
	openID := insertStream(func(stream *model.Stream) {
		stream.Circles = mapof.Object[id.Slice]{}
		stream.Groups["subscriber"] = id.Slice{model.MagicGroupIDAnonymous}
	})
	open := outbox.paywallBody(PaywallDelivery{StreamID: openID, Permissions: model.Permissions{model.MagicGroupIDAnonymous}})
	require.Equal(t, "<p>Free</p><p>Paid</p>", open(session, emailFollower("nobody@example.com")))

	// A Stream that cannot be loaded fails closed
	missing := outbox.paywallBody(PaywallDelivery{StreamID: primitive.NewObjectID(), Permissions: model.Permissions{currentCircle}})
	require.Empty(t, missing(session, emailFollower("subscriber@example.com")))

	// The Template's paywallAction removed before sending: nobody, whatever the task captured
	template.PaywallAction = ""
	templates.templates["paywalled"] = template
	removed := outbox.paywallBody(PaywallDelivery{StreamID: streamID, Permissions: model.Permissions{currentCircle}})
	require.Empty(t, removed(session, emailFollower("subscriber@example.com")))
}
