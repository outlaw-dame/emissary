package mastodon

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// TestNewDirectActivity_ConsentSignals puts the author's signals on the Note (searchable by its author
// alone) and repeats how it may be used on the Create, each with the context that declares them
func TestNewDirectActivity_ConsentSignals(t *testing.T) {

	user := model.NewUser()
	user.ProfileURL = "https://me.example/@me"
	user.PrivacyOptOut = true

	activity := newDirectActivityWithSignals("https://me.example", user.ProfileURL, "<p>hi</p>", "", "", nil, []string{"https://a.example/@alice"}, model.DirectMessageConsentSignals(&user))

	wrapper := activity.Map()
	require.Equal(t, "noindex, noai, noimageai", wrapper[model.PropertyXRobotsTag])
	require.Equal(t, 1, wrapper[model.PropertySPC])
	require.NotContains(t, wrapper, model.PropertySearchableBy, "who may find it is the Note's to say")
	require.Equal(t, sliceof.Any{vocab.ContextTypeActivityStreams, model.ContextConsentSignals}, wrapper[vocab.AtContext])

	note, ok := wrapper[vocab.PropertyObject].(mapof.Any)
	require.True(t, ok)
	require.Equal(t, []string{"https://me.example/@me"}, note[model.PropertySearchableBy])
	require.Equal(t, "noindex, noai, noimageai", note[model.PropertyXRobotsTag])
	require.Contains(t, note[vocab.AtContext], model.ContextConsentSignals)

	// Without signals the activity is what it was
	plain := newDirectActivity("https://me.example", user.ProfileURL, "<p>hi</p>", "", "", nil, []string{"https://a.example/@alice"}).Map()
	require.NotContains(t, plain, vocab.AtContext)
	require.NotContains(t, plain, model.PropertyXRobotsTag)
}

// TestSearchStatuses_SearchScope leaves out a post whose own search scope is narrower than public
func TestSearchStatuses_SearchScope(t *testing.T) {

	authorID := primitive.NewObjectID()
	consenting := map[primitive.ObjectID]bool{authorID: true}

	post := model.NewStream()
	post.NavigationID = model.StreamNavigationProfile
	post.AttributedTo.UserID = authorID

	for scope, expected := range map[string]bool{
		model.SearchScopeInherit:   true,
		model.SearchScopePublic:    true,
		model.SearchScopeFollowers: false,
		model.SearchScopeNone:      false,
	} {
		post.SearchScope = scope
		require.Equal(t, expected, authorConsentsToSearch(&post, consenting), scope)
	}
}
