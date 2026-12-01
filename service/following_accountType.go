package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/queries"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// RefreshAccountType copies the account type and automation flag that the followed actor declares
// onto the Following, writing only when either changed.  Connect calls it before its first save,
// and each poll calls it with the actor it just loaded, so an account that changes type is
// re-sorted in the Newsfeed within a day.
func (service *Following) RefreshAccountType(session data.Session, following *model.Following, actor streams.Document) error {

	accountType, isBot := model.AccountTypeOfActor(actor)

	if (following.AccountType == accountType) && (following.IsBot == isBot) {
		return nil
	}

	following.AccountType = accountType
	following.IsBot = isBot

	// A Following not yet saved is written whole by its caller
	if following.IsNew() {
		return nil
	}

	if err := queries.SetFollowingAccountType(session.Context(), service.collection(session), following.FollowingID, accountType, isBot); err != nil {
		return derp.Wrap(err, "service.Following.RefreshAccountType", "Saving account type", following.FollowingID)
	}

	return nil
}

// noteArticle marks the Following as a publisher of long-form writing the first time it delivers an
// Article of its own.  A boost or a reaction does not count: originType must be primary.
func (service *Following) noteArticle(session data.Session, following *model.Following, original streams.Document, originType string) error {

	if following.HasArticles || following.FollowingID.IsZero() {
		return nil
	}

	if (originType != model.OriginTypePrimary) || (original.Type() != vocab.ObjectTypeArticle) {
		return nil
	}

	if err := queries.SetFollowingHasArticles(session.Context(), service.collection(session), following.FollowingID); err != nil {
		return derp.Wrap(err, "service.Following.noteArticle", "Marking Following as a publisher", following.FollowingID)
	}

	following.HasArticles = true
	return nil
}

// PublicationIDs returns the IDs of the User's Followings whose posts belong in Subscriptions.  It
// combines every signal: what each account declares, whether the User chose Subscribe, whether the
// account publishes Articles (all three on the Following itself), and whether the User holds a
// subscription to a creator on this server, which only Privilege records know.
//
// RULE: Its cost follows the number of publications, never the number of follows.  The database returns
// only the Followings that qualify, and subscribed creators and their Circles load in one query each,
// because the result feeds every Subscriptions and For You page.  The filter mirrors
// model.Following.IsPublication, and an automated account never qualifies.
func (service *Following) PublicationIDs(session data.Session, user *model.User) (map[primitive.ObjectID]bool, error) {

	const location = "service.Following.PublicationIDs"

	result := make(map[primitive.ObjectID]bool)

	// Followings that qualify by their own signals
	criteria := exp.Equal("userId", user.UserID).
		AndNotEqual("isBot", true).
		And(exp.Or(
			exp.In("accountType", model.PublicationAccountTypes()),
			exp.Equal("relation", model.FollowingRelationSubscribe),
			exp.Equal("hasArticles", true),
		))

	if err := service.addFollowingIDs(session, criteria, result); err != nil {
		return nil, derp.Wrap(err, location, "Loading publications", user.UserID)
	}

	// Followings of local creators the User subscribes to
	subscribed, err := service.subscribedActorURLs(session, user)

	if err != nil {
		return nil, derp.Wrap(err, location, "Loading subscriptions", user.UserID)
	}

	if len(subscribed) > 0 {

		criteria := exp.Equal("userId", user.UserID).
			AndNotEqual("isBot", true).
			AndIn("profileUrl", subscribed)

		if err := service.addFollowingIDs(session, criteria, result); err != nil {
			return nil, derp.Wrap(err, location, "Loading subscribed follows", user.UserID)
		}
	}

	return result, nil
}

// addFollowingIDs adds the ID of every Following that matches the criteria
func (service *Following) addFollowingIDs(session data.Session, criteria exp.Expression, result map[primitive.ObjectID]bool) error {

	followings, err := service.QueryIDOnly(session, criteria)

	if err != nil {
		return err
	}

	for _, following := range followings {
		result[following.ID] = true
	}

	return nil
}

// subscribedActorURLs returns the ActivityPub actor URLs of the local Users this User subscribes to,
// matched by the email address or actor URL each Privilege is bound to.  A purchase counts, and so does
// membership in a Circle the creator features on their profile, which is a free tier's Subscribe.  A
// Circle the creator keeps unfeatured (a private Friends list) is their choice, not the reader's, so it
// does not count.  The email matches without regard to case, because a Privilege keeps the address as the
// buyer typed it at checkout.
func (service *Following) subscribedActorURLs(session data.Session, user *model.User) ([]string, error) {

	const location = "service.Following.subscribedActorURLs"

	clauses := []exp.Expression{
		exp.Equal("identifierType", model.IdentifierTypeActivityPub).AndEqual("identifierValue", user.ActivityPubURL()),
	}

	if emailAddress := model.NormalizeEmailAddress(user.EmailAddress); emailAddress != "" {
		clauses = append(clauses, exp.Equal("identifierType", model.IdentifierTypeEmail).AndEqual("identifierValue", emailAddress))
	}

	privileges, err := service.privilegeService.Range(session, exp.Or(clauses...), option.CaseSensitive(false))

	if err != nil {
		return nil, derp.Wrap(err, location, "Loading Privileges")
	}

	creatorIDs := make([]primitive.ObjectID, 0)
	circleIDs := make([]primitive.ObjectID, 0)

	for privilege := range privileges {

		if privilege.IsPurchase() {
			creatorIDs = append(creatorIDs, privilege.UserID)
		} else if privilege.IsCircle() {
			circleIDs = append(circleIDs, privilege.CircleID)
		}
	}

	// Only the Circles a creator features as tiers count (one query for all of them)
	if len(circleIDs) > 0 {

		circles, err := service.circleService.Range(session, exp.In("_id", circleIDs).AndEqual("isFeatured", true), option.Fields("_id", "userId"))

		if err != nil {
			return nil, derp.Wrap(err, location, "Loading Circles")
		}

		for circle := range circles {
			creatorIDs = append(creatorIDs, circle.UserID)
		}
	}

	if len(creatorIDs) == 0 {
		return []string{}, nil
	}

	// One query for every creator; one deleted since is simply absent
	creators, err := service.userService.Range(session, exp.In("_id", creatorIDs), option.Fields("_id", "profileUrl"))

	if err != nil {
		return nil, derp.Wrap(err, location, "Loading creators")
	}

	result := make([]string, 0, len(creatorIDs))

	for creator := range creators {
		result = append(result, creator.ActivityPubURL())
	}

	return result, nil
}
