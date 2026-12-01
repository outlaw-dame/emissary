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
// subscription, free or paid, to a creator on this server, which only Privilege records know.
func (service *Following) PublicationIDs(session data.Session, user *model.User) (map[primitive.ObjectID]bool, error) {

	const location = "service.Following.PublicationIDs"

	result := make(map[primitive.ObjectID]bool)

	followings, err := service.Range(session,
		exp.Equal("userId", user.UserID),
		option.Fields("_id", "profileUrl", "relation", "accountType", "isBot", "hasArticles"),
	)

	if err != nil {
		return nil, derp.Wrap(err, location, "Loading Followings", user.UserID)
	}

	// Actor URLs of the local creators this User subscribes to, built on first need
	var subscribed map[string]bool

	for following := range followings {

		if following.IsPublication() {
			result[following.FollowingID] = true
			continue
		}

		// RULE: An automated account never joins Subscriptions, paid or not
		if following.IsBot {
			continue
		}

		if subscribed == nil {
			if subscribed, err = service.subscribedActorURLs(session, user); err != nil {
				return nil, derp.Wrap(err, location, "Loading subscriptions", user.UserID)
			}
		}

		if subscribed[following.ProfileURL] {
			result[following.FollowingID] = true
		}
	}

	return result, nil
}

// subscribedActorURLs returns the ActivityPub actor URLs of the local Users this User subscribes to,
// matched by the email address or actor URL each Privilege is bound to.  A purchase counts, and so does
// membership in a Circle the creator features on their profile, which is a free tier's Subscribe.  A
// Circle the creator keeps unfeatured (a private Friends list) is their choice, not the reader's, so it
// does not count.  The email matches without regard to case, because a Privilege keeps the address as the
// buyer typed it at checkout.
func (service *Following) subscribedActorURLs(session data.Session, user *model.User) (map[string]bool, error) {

	const location = "service.Following.subscribedActorURLs"

	result := make(map[string]bool)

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

	creatorIDs := make(map[primitive.ObjectID]bool)

	for privilege := range privileges {

		if creatorIDs[privilege.UserID] {
			continue
		}

		if privilege.IsPurchase() {
			creatorIDs[privilege.UserID] = true
			continue
		}

		if !privilege.IsCircle() {
			continue
		}

		circle := model.NewCircle()

		if err := service.circleService.LoadByID(session, privilege.UserID, privilege.CircleID, &circle); err != nil {

			// A Circle deleted since is no longer anyone's tier
			if derp.IsNotFound(err) {
				continue
			}

			return nil, derp.Wrap(err, location, "Loading Circle", privilege.CircleID)
		}

		if circle.IsFeatured {
			creatorIDs[privilege.UserID] = true
		}
	}

	for creatorID := range creatorIDs {

		creator := model.NewUser()

		if err := service.userService.LoadByID(session, creatorID, &creator); err != nil {

			// A creator who has since been deleted is no longer anyone's subscription
			if derp.IsNotFound(err) {
				continue
			}

			return nil, derp.Wrap(err, location, "Loading creator", creatorID)
		}

		result[creator.ActivityPubURL()] = true
	}

	return result, nil
}
