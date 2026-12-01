package activitypub_user

import (
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/headers"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
)

// GetFeaturedTagsCollection serves a public User's featured hashtags (Mastodon's featuredTags collection)
func GetFeaturedTagsCollection(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.activitypub_user.GetFeaturedTagsCollection"

	// RULE: Only public users can be queried
	if !user.IsPublic {
		return derp.NotFound(location, "User not found")
	}

	// The collection is built from the User record alone, so the User's validators describe it
	headers.SetAll(ctx.Response().Header(), headers.VariantActivityPub, user)
	return ctx.JSON(http.StatusOK, user.FeaturedTagsCollectionJSONLD())
}
