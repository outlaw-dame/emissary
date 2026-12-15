package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/exp"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// This file holds the one definition of how a User's NewsItems split between Subscriptions and For You.
// The HTML newsfeed and the JSON timelines both build their filters here, so the two tabs cannot drift apart.

// nonNilIDs turns a nil list into an empty one.  MongoDB refuses $in and $nin with a null list.
func nonNilIDs(publicationIDs []primitive.ObjectID) []primitive.ObjectID {
	if publicationIDs == nil {
		return []primitive.ObjectID{}
	}

	return publicationIDs
}

// PublicationPostCriteria matches a publication's own post: any Following on record as delivering it as
// PRIMARY (primaryFollowingIds), or, for items saved before that list existed, a PRIMARY origin.
func PublicationPostCriteria(publicationIDs []primitive.ObjectID) exp.Expression {

	publicationIDs = nonNilIDs(publicationIDs)

	return exp.Or(
		exp.In("primaryFollowingIds", publicationIDs),
		exp.In("origin.followingId", publicationIDs).AndEqual("origin.type", model.OriginTypePrimary),
	)
}

// NotPublicationPostCriteria matches every NewsItem that PublicationPostCriteria does not, including items
// with no Following at all, such as followed hashtags.
func NotPublicationPostCriteria(publicationIDs []primitive.ObjectID) exp.Expression {

	publicationIDs = nonNilIDs(publicationIDs)

	return exp.And(
		exp.NotIn("primaryFollowingIds", publicationIDs),
		exp.Or(
			exp.NotIn("origin.followingId", publicationIDs),
			exp.NotEqual("origin.type", model.OriginTypePrimary),
		),
	)
}

// hasCollectionCriteria matches a NewsItem that names at least one saved Collection.  Asking for the first
// array element means a missing field, a null and an empty array all count as "no Collection".
func hasCollectionCriteria() exp.Expression {
	return exp.Exists("collectionIds.0")
}

// SubscriptionsAPICriteria matches what the Subscriptions tab shows over the JSON API: a publication's post
// or a post that a saved Collection brought.
func SubscriptionsAPICriteria(publicationIDs []primitive.ObjectID) exp.Expression {
	return exp.Or(
		PublicationPostCriteria(publicationIDs),
		hasCollectionCriteria(),
	)
}

// ForYouCriteria matches what the For You tab shows: everything Subscriptions leaves out, except items the
// User muted and dislikes (which are never shown in either feed as For You entries).  Collection-origin rows
// are left out even when their collectionIds ended up empty, because For You has no honest reason to give them.
func ForYouCriteria(publicationIDs []primitive.ObjectID) exp.Expression {
	return exp.And(
		NotPublicationPostCriteria(publicationIDs),
		exp.NotExists("collectionIds.0"),
		exp.NotEqual("origin.type", model.OriginTypeCollection),
		exp.NotEqual("stateId", model.NewsItemStateMuted),
		exp.NotEqual("origin.type", model.OriginTypeDislike),
	)
}
