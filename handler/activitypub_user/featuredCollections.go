package activitypub_user

import (
	"net/http"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/EmissarySocial/emissary/tools/headers"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/steranko"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// GetFeaturedCollections serves a public User's featuredCollections (FEP-7aa9): a Collection naming the User's
// FeaturedCollections, which holds the Recommends list only while it has an item it may federate
func GetFeaturedCollections(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.activitypub_user.GetFeaturedCollections"

	// RULE: Only public users can be queried
	if !user.IsPublic {
		return derp.NotFound(location, "User not found")
	}

	hasItems, err := factory.Recommendation().HasFeaturedItems(session, user)

	if err != nil {
		return derp.Wrap(err, location, "Reading the Recommends list", user.UserID)
	}

	user.HasFeaturedCollection = hasItems

	// The document depends on Recommendation rows as well as the User, so the User's validators do not
	// describe it, and none are sent
	headers.SetVariant(ctx.Response().Header(), headers.VariantActivityPub)
	return ctx.JSON(http.StatusOK, user.FeaturedCollectionsJSONLD())
}

// GetRecommendsCollection serves a public publication's Recommends list as an FEP-7aa9 FeaturedCollection, listing
// only the accounts that authorized it
func GetRecommendsCollection(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.activitypub_user.GetRecommendsCollection"

	// RULE: Only a public publication keeps a Recommends list
	if !user.IsPublic || !user.IsPublication() {
		return derp.NotFound(location, "Collection not found")
	}

	items, err := factory.Recommendation().FeaturedItems(session, user)

	if err != nil {
		return derp.Wrap(err, location, "Reading the Recommends list", user.UserID)
	}

	headers.SetVariant(ctx.Response().Header(), headers.VariantActivityPub)
	return ctx.JSON(http.StatusOK, user.RecommendsCollectionJSONLD(items))
}

// GetFeatureAuthorization serves one FEP-7aa9 FeatureAuthorization a User granted, so that any server can verify
// the User's consent to be featured in a collection.  A revoked stamp is gone (404), and so is every stamp while
// the User does not consent.
func GetFeatureAuthorization(ctx *steranko.Context, factory *service.Factory, session data.Session, user *model.User) error {

	const location = "handler.activitypub_user.GetFeatureAuthorization"

	// RULE: Only public users can be queried
	if !user.IsPublic {
		return derp.NotFound(location, "FeatureAuthorization not found")
	}

	featureAuthorizationID, err := primitive.ObjectIDFromHex(ctx.Param("authorizationId"))

	if err != nil {
		return derp.NotFound(location, "FeatureAuthorization not found")
	}

	authorization := model.NewFeatureAuthorization()

	if err := factory.FeatureAuthorization().LoadLive(session, user.UserID, featureAuthorizationID, &authorization); err != nil {
		return derp.Wrap(err, location, "Loading FeatureAuthorization", featureAuthorizationID)
	}

	// RULE: A stamp is served only while the User still consents.  A revocation that raced a FeatureRequest on
	// another server can leave a live row behind; this check, on the User as loaded for this request, keeps it
	// from ever verifying.
	if !factory.FeatureAuthorization().IsServable(user, &authorization) {
		return derp.NotFound(location, "FeatureAuthorization not found")
	}

	headers.SetVariant(ctx.Response().Header(), headers.VariantActivityPub)
	return ctx.JSON(http.StatusOK, authorization.JSONLD(user.ActivityPubURL()))
}
