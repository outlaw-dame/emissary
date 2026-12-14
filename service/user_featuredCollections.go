package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// populateFeaturedCollections sets User.HasFeaturedCollection, which GetJSONLD reads to decide whether the actor
// names its FeaturedCollections.  Only a publication has any, so nobody else costs a query.
func (service *User) populateFeaturedCollections(session data.Session, user *model.User) error {

	user.HasFeaturedCollection = false

	if !user.IsPublication() || (service.recommendationService == nil) {
		return nil
	}

	hasItems, err := service.recommendationService.HasFeaturedItems(session, user)

	if err != nil {
		return derp.Wrap(err, "service.User.populateFeaturedCollections", "Reading the Recommends list", user.UserID)
	}

	user.HasFeaturedCollection = hasItems
	return nil
}

// RefreshProfileFingerprint federates a User's actor when something outside the User record changed it (today:
// their Recommends list gaining its first federated item, or losing its last).  It never saves the User record
// whole, which would overwrite a profile edit made on another server meanwhile: the new fingerprint is written
// with one conditional update matched on the old one, and only the call that wrote it sends the Update, so two
// servers refreshing at once send one between them.
func (service *User) RefreshProfileFingerprint(session data.Session, userID primitive.ObjectID) error {

	const location = "service.User.RefreshProfileFingerprint"

	user := model.NewUser()

	if err := service.LoadByID(session, userID, &user); err != nil {
		return derp.Wrap(err, location, "Loading User", userID)
	}

	if err := service.populateFeaturedCollections(session, &user); err != nil {
		return derp.Wrap(err, location, "Reading featured collections", userID)
	}

	newFingerprint, err := user.CalcProfileFingerprint()

	if err != nil {
		return derp.Wrap(err, location, "Calculating profile fingerprint", userID)
	}

	if newFingerprint == user.ProfileFingerprint {
		return nil
	}

	changed, err := queries.UserSetProfileFingerprint(session.Context(), service.collection(session), userID, user.ProfileFingerprint, newFingerprint)

	if err != nil {
		return derp.Wrap(err, location, "Saving profile fingerprint", userID)
	}

	if !changed {
		return nil
	}

	user.ProfileFingerprint = newFingerprint

	if err := service.sendProfileUpdate(session, &user); err != nil {
		return derp.Wrap(err, location, "Sending profile Update", userID)
	}

	return nil
}

// revokeFeatureConsent revokes the stamps a User granted once they no longer consent.  A User who is not both
// public and discoverable revokes every stamp (each remote collection's owner is sent a Delete).  A User who only
// turned off "Let publications recommend me" stops being federated by this server's Recommends lists, which are
// the only lists that setting governs.
func (service *User) revokeFeatureConsent(session data.Session, user *model.User) error {

	if service.featureAuthService == nil {
		return nil
	}

	if !decideFeatureRequest(user, false) {
		return service.featureAuthService.RevokeAll(session, user)
	}

	if user.NoRecommend {
		return service.featureAuthService.RevokeLocal(session, user)
	}

	return nil
}

// reconcileSavedCollections takes the posts a saved Collection stored off the feeds of the Users who saved it,
// once a change to this User means the Collection may no longer carry them.  It covers both sides of an account:
//   - as a list's owner, a User who is no longer a public publication, or has moved or been deleted, has a
//     Collection that carries nobody (Recommendation.AuthorizedMembers);
//   - as a member of other people's lists, a User who opted out of being recommended, went private, stopped being
//     a publication, or moved is no longer carried by them.
//
// Each side costs one indexed read when it applies and nobody saved the list, and queues one task per list that
// someone did save, which is signed per Collection so repeated saves collapse.  Nothing here can fail the
// save: a miss is reported and the Index task's rotating check repairs it.
func (service *User) reconcileSavedCollections(session data.Session, user *model.User) {

	if service.recommendationService == nil {
		return
	}

	if !user.PublishesCollection() {
		service.recommendationService.ReconcileOwnerIfSaved(session, user.UserID)
	}

	if user.NoRecommend || !user.IsPublic || !user.IsPublication() || (user.MovedTo != "") || user.IsDeleted() {
		service.recommendationService.ReconcileFeaturing(session, user.ActivityPubURL())
	}

	// A User who moved is replaced, on every list that names them, by the account they moved to (once that
	// account agrees).  Queued on every save while moved, so a lost task is queued again.
	if (user.MovedTo != "") && !user.IsDeleted() {
		service.recommendationService.QueueFollowMove(session, user.ActivityPubURL())
	}
}
