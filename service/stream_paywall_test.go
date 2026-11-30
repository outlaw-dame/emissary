package service

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/tools/id"
	"github.com/EmissarySocial/emissary/tools/set"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestStream_PaywallPermissions: the permissions that read a restricted body are the ones granted the
// roles of the Template's paywallAction in the Stream's state, and a misconfigured Template, an
// unpublished Stream, or a Stream with no restricted body names none (so nobody gets the paid email)
func TestStream_PaywallPermissions(t *testing.T) {

	circleID := primitive.NewObjectID()

	template := model.NewTemplate("paywalled", nil)
	template.PaywallAction = "view-premium"
	template.Actions["view-premium"] = model.Action{
		AccessList: mapof.Object[sliceof.String]{"published": {"subscriber"}},
	}

	templates := &Template{templates: set.Map[model.Template]{"paywalled": template}}
	streamService := &Stream{templateService: templates}

	stream := model.NewStream()
	stream.TemplateID = "paywalled"
	stream.StateID = "published"
	stream.Circles["subscriber"] = id.Slice{circleID}
	stream.Content = model.Content{Format: model.ContentFormatHTML, HTML: "<p>Free</p>"}
	stream.ContentRestricted = model.Content{Format: model.ContentFormatHTML, HTML: "<p>Paid</p>"}

	require.Equal(t, model.Permissions{circleID}, streamService.PaywallPermissions(&stream))
	require.Len(t, streamService.paywallOptions(&stream), 1)

	// Not yet published: the action grants nobody in this state
	draft := stream
	draft.StateID = "default"
	require.Empty(t, streamService.PaywallPermissions(&draft))

	// No restricted body
	free := stream
	free.ContentRestricted = model.NewContent()
	require.Empty(t, streamService.PaywallPermissions(&free))
	require.Empty(t, streamService.paywallOptions(&free))

	// A Template that names no paywallAction, or one it does not define
	template.PaywallAction = ""
	templates.templates["paywalled"] = template
	require.Empty(t, streamService.PaywallPermissions(&stream))

	template.PaywallAction = "missing"
	templates.templates["paywalled"] = template
	require.Empty(t, streamService.PaywallPermissions(&stream))

	// An unknown Template
	unknown := stream
	unknown.TemplateID = "unknown"
	require.Empty(t, streamService.PaywallPermissions(&unknown))
}
