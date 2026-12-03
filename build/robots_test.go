package build

import (
	"net/http"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestStreamRobots writes noindex from search consent and the AI-use signals from the author's setting, for a
// User's own post; a website page gets noindex alone when it may not be indexed, and never an AI signal
func TestStreamRobots(t *testing.T) {

	author := model.NewUser()
	author.IsIndexable = true

	post := indexableTestStream(author.UserID)

	directives, contentUsage := streamRobots(&post, authorLoader(author))
	require.Equal(t, "noai, noimageai", directives, "AI training is refused by default")
	require.Equal(t, "train-ai=n", contentUsage)

	author.AllowAITraining = true
	directives, contentUsage = streamRobots(&post, authorLoader(author))
	require.Equal(t, "", directives)
	require.Equal(t, "", contentUsage)

	author.IsIndexable = false
	directives, _ = streamRobots(&post, authorLoader(author))
	require.Equal(t, "noindex", directives)

	// A narrowed search scope (FEP-268d) keeps the page out of search engines too
	author.IsIndexable = true
	post.SearchScope = model.SearchScopeFollowers
	directives, _ = streamRobots(&post, authorLoader(author))
	require.Equal(t, "noindex", directives)

	// An author who cannot be loaded fails closed on every count
	missing := indexableTestStream(primitive.NewObjectID())
	directives, contentUsage = streamRobots(&missing, authorLoader(author))
	require.Equal(t, "noindex, noai, noimageai", directives)
	require.Equal(t, "train-ai=n", contentUsage)

	// A website page loads nobody, and carries no AI signal
	noLoad := func(primitive.ObjectID, *model.User) error {
		require.Fail(t, "a website page loads no author")
		return nil
	}

	page := indexableTestPage(author.UserID)
	directives, contentUsage = streamRobots(&page, noLoad)
	require.Equal(t, "", directives)
	require.Equal(t, "", contentUsage)

	page.DefaultAllow = model.Permissions{}
	directives, _ = streamRobots(&page, noLoad)
	require.Equal(t, "noindex", directives)
}

// TestRobotsDirectives_Builders: a profile follows its owner, an authentication page is never indexed, and
// every other page refuses nothing
func TestRobotsDirectives_Builders(t *testing.T) {

	require.Equal(t, "", Common{}.RobotsDirectives())
	require.Equal(t, "", Common{}.ContentUsage())
	require.Equal(t, "noindex", Theme{}.RobotsDirectives())
	require.Equal(t, "noindex", PasswordReset{}.RobotsDirectives())
	require.Equal(t, "noindex", OAuthAuthorization{}.RobotsDirectives())
	require.Equal(t, "noindex", model.Domain{}.RobotsDirectives())

	outbox := Outbox{_user: &model.User{IsIndexable: false}}
	require.Equal(t, "noindex, noai, noimageai", outbox.RobotsDirectives())
	require.Equal(t, "train-ai=n", outbox.ContentUsage())

	outbox = Outbox{_user: &model.User{IsIndexable: true, AllowAITraining: true}}
	require.Equal(t, "", outbox.RobotsDirectives())
	require.Equal(t, "", outbox.ContentUsage())
}

// TestSetRobotsHeaders writes X-Robots-Tag and Content-Usage beside the meta tag, and nothing when empty
func TestSetRobotsHeaders(t *testing.T) {

	header := http.Header{}
	setRobotsHeaders(header, Outbox{_user: &model.User{IsIndexable: true}})
	require.Equal(t, "noai, noimageai", header.Get("X-Robots-Tag"))
	require.Equal(t, "train-ai=n", header.Get("Content-Usage"))

	header = http.Header{}
	setRobotsHeaders(header, Outbox{_user: &model.User{IsIndexable: true, AllowAITraining: true}})
	require.Empty(t, header)
}
