package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
)

// AuthorizedMembers returns the rows of an owner's Recommends list that the list may show to anyone and carry
// to other servers: rows nobody but the owner is kept from seeing, whose account also authorized this list
// (FEP-7aa9).  The second result is FALSE when the owner has no Collection to read at all, because it is not a
// public publication, has moved, or is deleted.
//
// This is the one rule for who counts as a member of a Collection.  The Mastodon API, the FeaturedCollection
// that federates, and the reader that brings members' posts into a saver's feed all go through it, so none of
// them can show or fetch an account the others would refuse.
func (service *Recommendation) AuthorizedMembers(session data.Session, owner *model.User) ([]model.RecommendationItem, bool, error) {

	if !owner.PublishesCollection() {
		return nil, false, nil
	}

	visible, err := service.QueryVisible(session, owner.UserID, false)

	if err != nil {
		return nil, false, derp.Wrap(err, "service.Recommendation.AuthorizedMembers", "Querying Recommends list", owner.UserID)
	}

	return authorizedMembers(visible), true, nil
}

// authorizedMembers keeps the rows that anyone may see whose account authorized the list.  It reads nothing.
func authorizedMembers(items []model.RecommendationItem) []model.RecommendationItem {

	result := make([]model.RecommendationItem, 0, len(items))

	for _, item := range items {
		if item.IsVisibleToOthers() && item.IsFeatureAuthorized() {
			result = append(result, item)
		}
	}

	return result
}
