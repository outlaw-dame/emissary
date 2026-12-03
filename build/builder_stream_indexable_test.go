package build

import (
	"html/template"
	"strings"
	"testing"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/derp"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// indexableTestStream returns a published Stream that anonymous visitors may view, written by authorID
func indexableTestStream(authorID primitive.ObjectID) model.Stream {
	stream := model.NewStream()
	stream.PublishDate = time.Now().Add(-time.Hour).Unix()
	stream.DefaultAllow = model.Permissions{model.MagicGroupIDAnonymous}
	stream.AttributedTo.UserID = authorID
	return stream
}

// authorLoader returns a loader that finds only the provided User
func authorLoader(author model.User) func(primitive.ObjectID, *model.User) error {
	return func(userID primitive.ObjectID, target *model.User) error {
		if userID != author.UserID {
			return derp.NotFound("test", "no such User")
		}
		*target = author
		return nil
	}
}

// TestStream_IsIndexable: a Stream page is indexable only while it is published, public, and written
// by an author who consents to search, so includes-head writes "noindex" on everything else
func TestStream_IsIndexable(t *testing.T) {

	consenting := model.NewUser()
	consenting.IsIndexable = true

	refusing := model.NewUser()
	refusing.IsIndexable = false

	// The author consents, or does not
	public := indexableTestStream(consenting.UserID)
	require.True(t, streamIsIndexable(&public, authorLoader(consenting)))

	optedOut := indexableTestStream(refusing.UserID)
	require.False(t, streamIsIndexable(&optedOut, authorLoader(refusing)))

	// A private Stream is never indexable, whoever wrote it
	private := indexableTestStream(consenting.UserID)
	private.DefaultAllow = model.Permissions{}
	require.False(t, streamIsIndexable(&private, authorLoader(consenting)))

	// Nor is an unpublished one
	unpublished := indexableTestStream(consenting.UserID)
	unpublished.PublishDate = time.Now().Add(time.Hour).Unix()
	require.False(t, streamIsIndexable(&unpublished, authorLoader(consenting)))

	// An author who cannot be found fails closed
	missing := indexableTestStream(primitive.NewObjectID())
	require.False(t, streamIsIndexable(&missing, authorLoader(consenting)))

	// A Stream with no local author keeps the default, and reads nobody
	orphan := indexableTestStream(primitive.NilObjectID)
	require.True(t, streamIsIndexable(&orphan, func(primitive.ObjectID, *model.User) error {
		t.Fatal("a Stream with no local author must not load one")
		return nil
	}))
}

// TestStream_NoIndexDirective renders the exact conditional both Emissary's and Qwertylicious'
// includes-head use, against the Stream builder's rule
func TestStream_NoIndexDirective(t *testing.T) {

	head := template.Must(template.New("head").Parse(
		`{{- if not .IsIndexable }}<meta name="robots" content="noindex">{{- end }}`))

	render := func(indexable bool) string {
		var buffer strings.Builder
		require.NoError(t, head.Execute(&buffer, struct{ IsIndexable bool }{indexable}))
		return buffer.String()
	}

	refusing := model.NewUser()
	article := indexableTestStream(refusing.UserID)

	require.Equal(t, `<meta name="robots" content="noindex">`, render(streamIsIndexable(&article, authorLoader(refusing))))

	consenting := model.NewUser()
	consenting.IsIndexable = true
	article = indexableTestStream(consenting.UserID)

	require.Equal(t, "", render(streamIsIndexable(&article, authorLoader(consenting))))
}
