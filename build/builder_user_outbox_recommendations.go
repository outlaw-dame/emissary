package build

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/sliceof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RecommendationView is one row of a Recommends list as a template draws it: the row, its flags, and the
// recommended account's actor document
type RecommendationView struct {
	model.RecommendationItem
	Actor streams.Document // The recommended actor, loaded through the viewer's ActivityStream client; empty when it cannot be loaded
}

// RecommendingMeView is one publication's list that includes the User, as a template draws it
type RecommendingMeView struct {
	model.Recommendation
	Owner model.PersonLink // The publication that keeps the list
}

// OwnerID returns the publication's UserID, as a string, for the remove-recommendation-self step's "ownerId"
func (view RecommendingMeView) OwnerID() string {
	return view.UserID.Hex()
}

/******************************************
 * Recommends list
 ******************************************/

// IsPublication returns TRUE when this User's account type is a publication's, so it may keep a Recommends list
func (w Outbox) IsPublication() bool {
	return w._user.IsPublication()
}

// RecommendsName returns the name of this User's Recommends list
func (w Outbox) RecommendsName() string {
	return w._user.RecommendsName
}

// RecommendsSummary returns the description of this User's Recommends list (plain text)
func (w Outbox) RecommendsSummary() string {
	return w._user.RecommendsSummary
}

// AllowRecommend returns TRUE unless this User turned off "Let publications recommend me"
func (w Outbox) AllowRecommend() bool {
	return !w._user.NoRecommend
}

// Recommendations returns this User's Recommends list as the viewer may see it, in the owner's order.  The
// owner sees every row, each marked with IsRemoved (the account took itself off this list) and IsOptedOut
// (the account now refuses to be recommended); everyone else never receives such a row.  Each actor is loaded
// through the viewer's own ActivityStream client, from the shared cache when it can be: an actor that cannot
// be loaded is reported and drawn from an empty document, and never fails the page.
func (w Outbox) Recommendations() (sliceof.Object[RecommendationView], error) {

	const location = "build.Outbox.Recommendations"

	items, err := w._factory.Recommendation().QueryVisible(w._session, w._user.UserID, w.IsMyself())

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying Recommendations", w._user.UserID)
	}

	result := make(sliceof.Object[RecommendationView], 0, len(items))

	for _, item := range items {
		result = append(result, RecommendationView{
			RecommendationItem: item,
			Actor:              w.ActivityStream(item.ActorID),
		})
	}

	return result, nil
}

// RecommendationCount returns how many rows of this User's list the viewer may see
func (w Outbox) RecommendationCount() (int, error) {

	items, err := w._factory.Recommendation().QueryVisible(w._session, w._user.UserID, w.IsMyself())

	if err != nil {
		return 0, derp.Wrap(err, "build.Outbox.RecommendationCount", "Querying Recommendations", w._user.UserID)
	}

	return len(items), nil
}

// RecommendingMe returns the publications whose lists include this User, newest first.  Only the User may see
// them, so anyone else receives an empty list.  Each row's OwnerID is what remove-recommendation-self takes.
func (w Outbox) RecommendingMe() (sliceof.Object[RecommendingMeView], error) {

	const location = "build.Outbox.RecommendingMe"

	result := make(sliceof.Object[RecommendingMeView], 0)

	if !w.IsMyself() {
		return result, nil
	}

	rows, err := w._factory.Recommendation().QueryRecommendingMe(w._session, w._user)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying Recommendations", w._user.UserID)
	}

	if len(rows) == 0 {
		return result, nil
	}

	ownerIDs := make([]primitive.ObjectID, 0, len(rows))
	for _, row := range rows {
		ownerIDs = append(ownerIDs, row.UserID)
	}

	owners, err := w._factory.User().Query(w._session, exp.In("_id", ownerIDs))

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying publications", w._user.UserID)
	}

	ownersByID := make(map[primitive.ObjectID]model.User, len(owners))
	for _, owner := range owners {
		ownersByID[owner.UserID] = owner
	}

	for _, row := range rows {

		// A list whose owner is gone no longer includes anyone
		owner, exists := ownersByID[row.UserID]

		if !exists {
			continue
		}

		result = append(result, RecommendingMeView{Recommendation: row, Owner: owner.PersonLink()})
	}

	return result, nil
}

/******************************************
 * Collections that feature this User (FEP-7aa9)
 ******************************************/

// FeaturedInView is one Collection the User consented to be featured in, as a template draws it
type FeaturedInView struct {
	model.FeatureAuthorization
	Collection streams.Document // The FeaturedCollection as this server's cache holds it, or a document holding only its id
}

// FeatureAuthorizationID returns the stamp's ID, as a string, for the remove-feature-self step's "featureAuthorizationId"
func (view FeaturedInView) FeatureAuthorizationID() string {
	return view.FeatureAuthorization.FeatureAuthorizationID.Hex()
}

// CollectionName returns the Collection's name, or its address when its name cannot be read
func (view FeaturedInView) CollectionName() string {

	if name := view.Collection.Name(); name != "" {
		return name
	}

	return view.CollectionID
}

// FeaturedIn returns the Collections this User is featured in, newest first, at most service.FeaturedInMaxItems:
// the live FeatureAuthorizations the User granted, except those for Recommends lists on this server, which
// RecommendingMe already lists.  Only the User may see them, so anyone else receives an empty list.  Each row's
// FeatureAuthorizationID is what remove-feature-self takes.
//
// RULE: Nothing is fetched while the page renders.  Every collection id was chosen by whoever sent the request,
// so each Collection is read from this server's cache alone, in one query, and one that is not cached is drawn
// by its address.
func (w Outbox) FeaturedIn() (sliceof.Object[FeaturedInView], error) {

	const location = "build.Outbox.FeaturedIn"

	result := make(sliceof.Object[FeaturedInView], 0)

	if !w.IsMyself() {
		return result, nil
	}

	authorizations, _, err := w._factory.FeatureAuthorization().QueryFeaturedIn(w._session, w._user.UserID, service.FeaturedInMaxItems)

	if err != nil {
		return nil, derp.Wrap(err, location, "Querying FeatureAuthorizations", w._user.UserID)
	}

	collectionIDs := make([]string, 0, len(authorizations))
	for _, authorization := range authorizations {
		collectionIDs = append(collectionIDs, authorization.CollectionID)
	}

	cached := w._factory.ActivityStream().LoadCachedByURLs(w._session.Context(), collectionIDs)

	for _, authorization := range authorizations {

		collection, exists := cached[authorization.CollectionID]

		if !exists {
			collection = streams.NewDocument(map[string]any{vocab.PropertyID: authorization.CollectionID})
		}

		result = append(result, FeaturedInView{
			FeatureAuthorization: authorization,
			Collection:           collection,
		})
	}

	return result, nil
}
