package build

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/model/step"
	"github.com/benpate/derp"
	"github.com/benpate/rosetta/mapof"
	"github.com/stretchr/testify/require"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// newSetBookmarkStep parses a set-bookmark step with its default attributes, as a template would
func newSetBookmarkStep(t *testing.T) StepSetBookmark {
	t.Helper()
	parsed, err := step.NewSetBookmark(mapof.Any{}, nil)
	require.NoError(t, err)
	return StepSetBookmark(parsed)
}

// newSetBookmarkBuilder is the smallest builder the step's refusals can run against: no factory, so a
// test that reached the Bookmark service would panic rather than pass
func newSetBookmarkBuilder(target string, authorization model.Authorization) Stream {

	stream := model.NewStream()
	request := httptest.NewRequest(http.MethodPost, target, nil)

	return Stream{
		_stream: &stream,
		CommonWithTemplate: CommonWithTemplate{
			Common: Common{
				_request:       request,
				_authorization: authorization,
			},
		},
	}
}

// TestStepSetBookmark_Refusals pins the requests the step refuses before it touches the database
func TestStepSetBookmark_Refusals(t *testing.T) {

	signedIn := model.NewAuthorization()
	signedIn.UserID = primitive.NewObjectID()

	samples := []struct {
		name          string
		target        string
		authorization model.Authorization
		check         func(error) bool
	}{
		{"anonymous", "/@me/newsfeed/bookmark?url=https%3A%2F%2Fexample.com%2Fp&value=true", model.NewAuthorization(), derp.IsUnauthorized},
		{"no url", "/@me/newsfeed/bookmark?value=true", signedIn, derp.IsBadRequest},
		{"javascript url", "/@me/newsfeed/bookmark?url=javascript%3Aalert(1)&value=true", signedIn, derp.IsBadRequest},
		{"relative url", "/@me/newsfeed/bookmark?url=%2Fp&value=true", signedIn, derp.IsBadRequest},
		{"unknown value", "/@me/newsfeed/bookmark?url=https%3A%2F%2Fexample.com%2Fp&value=maybe", signedIn, derp.IsBadRequest},
	}

	for _, sample := range samples {
		t.Run(sample.name, func(t *testing.T) {

			result := applyBehavior(newSetBookmarkStep(t).Post(newSetBookmarkBuilder(sample.target, sample.authorization), nil))
			require.True(t, result.Halt)
			require.True(t, sample.check(result.Error), "%v", result.Error)
		})
	}

	// A GET never changes a bookmark
	require.Nil(t, newSetBookmarkStep(t).Get(newSetBookmarkBuilder("/@me/newsfeed/bookmark?url=x&value=true", signedIn), nil))
}

// TestIsBookmarkableURL pins which addresses a bookmark may store
func TestIsBookmarkableURL(t *testing.T) {

	require.True(t, isBookmarkableURL("https://example.com/@writer/post"))
	require.True(t, isBookmarkableURL("http://example.com/p"))

	require.False(t, isBookmarkableURL(""))
	require.False(t, isBookmarkableURL("/relative/path"))
	require.False(t, isBookmarkableURL("javascript:alert(1)"))
	require.False(t, isBookmarkableURL("data:text/html,hi"))
	require.False(t, isBookmarkableURL("https://"))
	require.False(t, isBookmarkableURL("https://example.com/"+string(make([]byte, maxBookmarkURLLength))))
}
