package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/derp"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// NotifyRecommend tells a local User that a local publication added them to its Recommends list.  It runs in
// the caller's session, so the Notification is written in the same transaction as the Recommendation, and the
// SSE nudge, the notification log entry, and the Web Push task are published only after that commit (see
// notify).  The recipient's Rules apply as they do to an inbound activity: a publication the recipient blocked
// or muted notifies nothing.
//
// RULE: One publication notifies one User once.  The activity id names the pair, not the row, so deleting and
// adding the same account again finds the same Notification, and the notification surfaces only the first
// time (notifyWith's firstTimeOnly): a refresh is silent, and so is a new copy of one already deleted.
func (service *Notification) NotifyRecommend(session data.Session, recipient *model.User, owner *model.User) error {

	activity := recommendActivity(service.host, recipient, owner)

	notification := service.newNotification(recipient, model.NotificationTypeRecommend, activity)
	notification.ObjectURL = owner.ActivityPubURL()
	notification.ObjectSummary = plainText(recommendsName(owner))

	return service.notifyWith(session, recipient, activity, &notification, true)
}

// RetractRecommend deletes the RECOMMEND notification that one publication's list sent one User, when the
// owner takes the User off the list or the User removes themself.  Only that pair's notification is touched,
// and one that is already gone needs nothing.
func (service *Notification) RetractRecommend(session data.Session, ownerID primitive.ObjectID, recipientID primitive.ObjectID) error {

	activityID := recommendActivityID(service.host, ownerID, recipientID)

	if err := service.DeleteByActivityID(session, recipientID, activityID, "Recommendation removed"); err != nil {
		return derp.Wrap(err, "service.Notification.RetractRecommend", "Deleting RECOMMEND notification", ownerID, recipientID)
	}

	return nil
}

// recommendActivityID returns the id of the activity that tells one User one publication recommends them.  It
// is built from the two UserIDs, which never change, and not from a profile URL, which changes with a
// username.  It never federates.
func recommendActivityID(host string, ownerID primitive.ObjectID, recipientID primitive.ObjectID) string {
	return host + "/@" + ownerID.Hex() + "/recommends/" + recipientID.Hex()
}

// recommendActivity describes a recommendation as the activity the notification funnel reads: an Add of the
// recipient to the owner's Recommends list.  It never federates; it exists so a local recommendation passes
// through the same Rules, dedup, and channel settings as a remote activity.  Its id is stable per owner and
// recipient (recommendActivityID).  The actor is embedded and the object is a bare URL, so building the
// notification reads nothing from the network.
func recommendActivity(host string, recipient *model.User, owner *model.User) streams.Document {

	actor := mapof.Any{
		vocab.PropertyID:                owner.ActivityPubURL(),
		vocab.PropertyType:              model.ActorTypeOfAccountType(owner.AccountType),
		vocab.PropertyName:              owner.DisplayName,
		vocab.PropertyPreferredUsername: owner.Username,
		vocab.PropertyInbox:             owner.ActivityPubInboxURL(),
	}

	if iconURL := owner.ActivityPubIconURL(); iconURL != "" {
		actor[vocab.PropertyIcon] = mapof.Any{
			vocab.PropertyType: vocab.ObjectTypeImage,
			vocab.PropertyURL:  iconURL,
		}
	}

	return streams.NewDocument(mapof.Any{
		vocab.PropertyID:     recommendActivityID(host, owner.UserID, recipient.UserID),
		vocab.PropertyType:   vocab.ActivityTypeAdd,
		vocab.PropertyActor:  actor,
		vocab.PropertyObject: recipient.ActivityPubURL(),
	})
}

// recommendsName returns the name of a publication's Recommends list, or a plain default when it has none
func recommendsName(owner *model.User) string {

	if owner.RecommendsName != "" {
		return owner.RecommendsName
	}

	return "Recommends"
}
