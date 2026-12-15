package build

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/rosetta/sliceof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RecommendationView is one row of a Recommends list as a template draws it: the row, its flags, and the
// recommended account's actor document
type RecommendationView struct {
	model.RecommendationItem
	Actor streams.Document // The recommended actor's name and icon, as this server stores them; empty when it knows none
}

// RecommendingMeView is one publication's list that includes the User, as a template draws it
type RecommendingMeView struct {
	model.Recommendation
	Owner model.PersonLink // The publication that keeps the list.  Its EmailAddress is always empty.
}

// recommendationMemo holds one request's read of a Recommends list, shared by every copy of the Outbox builder,
// so a page that draws the list and its count reads the database once
type recommendationMemo struct {
	loaded bool
	items  []model.RecommendationItem
}

// recommendationListChanger is a builder whose Recommends list a step has just changed
type recommendationListChanger interface {
	forgetRecommendations()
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

// RecommendsTopic returns the hashtag that describes this User's Recommends list, without "#", or "" when the
// owner chose none (FEP-7aa9's `topic`, Mastodon's Collection `tag`)
func (w Outbox) RecommendsTopic() string {
	return w._user.RecommendsTopicName()
}

// AllowRecommend returns TRUE unless this User turned off "Let publications recommend me"
func (w Outbox) AllowRecommend() bool {
	return !w._user.NoRecommend
}

// Recommendations returns this User's Recommends list as the viewer may see it, in the owner's order.  The
// owner sees every row, each marked with IsRemoved (the account took itself off this list), IsOptedOut (the
// account now refuses to be recommended), IsIneligible (it can no longer be recommended), IsUnverified (a
// remote account not read yet), and IsNotRead (a local account that keeps search indexing off: still listed,
// but not read into saved Collections, with NotReadReason as the sentence; set for the owner only); everyone else never receives such a row.  Each Actor is built from what the
// database stores (a local User, or a remote account's stored profile), never fetched, because this runs on
// every profile view and inside the POST transaction that redraws the settings list.
func (w Outbox) Recommendations() (sliceof.Object[RecommendationView], error) {

	items, err := w.recommendationItems()

	if err != nil {
		return nil, derp.Wrap(err, "build.Outbox.Recommendations", "Querying Recommendations", w._user.UserID)
	}

	result := make(sliceof.Object[RecommendationView], 0, len(items))

	for _, item := range items {
		result = append(result, RecommendationView{
			RecommendationItem: item,
			Actor:              recommendedActorDocument(item),
		})
	}

	return result, nil
}

// RecommendationCount returns how many rows of this User's list the viewer may see, from the same read as
// Recommendations
func (w Outbox) RecommendationCount() (int, error) {

	items, err := w.recommendationItems()

	if err != nil {
		return 0, derp.Wrap(err, "build.Outbox.RecommendationCount", "Querying Recommendations", w._user.UserID)
	}

	return len(items), nil
}

// recommendationItems reads this User's list as the viewer may see it, once per request
func (w Outbox) recommendationItems() ([]model.RecommendationItem, error) {

	if (w._recommendations != nil) && w._recommendations.loaded {
		return w._recommendations.items, nil
	}

	items, err := w._factory.Recommendation().QueryVisible(w._session, w._user.UserID, w.IsMyself())

	if err != nil {
		return nil, err
	}

	if w._recommendations != nil {
		w._recommendations.loaded = true
		w._recommendations.items = items
	}

	return items, nil
}

// forgetRecommendations drops this request's read of the list, after a step changed it.  Implements
// recommendationListChanger.
func (w Outbox) forgetRecommendations() {
	if w._recommendations != nil {
		*w._recommendations = recommendationMemo{}
	}
}

// recommendedActorDocument builds the actor document a template reads (.Actor.Name, .Actor.Icon) from the name
// and avatar the database stores.  It has no client, so nothing it is asked for is ever fetched.
func recommendedActorDocument(item model.RecommendationItem) streams.Document {

	actor := mapof.Any{
		vocab.PropertyID: item.ActorID,
	}

	if item.ActorName != "" {
		actor[vocab.PropertyName] = item.ActorName
	}

	if item.ActorIconURL != "" {
		actor[vocab.PropertyIcon] = item.ActorIconURL
	}

	return streams.NewDocument(actor)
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

	owners, err := w._factory.User().Query(w._session, exp.In("_id", ownerIDs), option.Fields("_id", "displayName", "username", "profileUrl", "iconId"))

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

		result = append(result, RecommendingMeView{Recommendation: row, Owner: recommendingOwnerLink(&owner)})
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

// recommendingOwnerLink returns the publication that keeps a list as a template may draw it: its name, address,
// and avatar, and never its email address
func recommendingOwnerLink(owner *model.User) model.PersonLink {
	result := owner.PersonLink()
	result.EmailAddress = ""
	return result
}
