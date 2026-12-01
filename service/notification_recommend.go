package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/hannibal/streams"
	"github.com/benpate/hannibal/vocab"
	"github.com/benpate/rosetta/mapof"
)

// NotifyRecommend tells a local User that a local publication added them to its Recommends list.  It runs in
// the caller's session, so the Notification is written in the same transaction as the Recommendation, and the
// SSE nudge, the notification log entry, and the Web Push task are published only after that commit (see
// notify).  The recipient's Rules apply as they do to an inbound activity: a publication the recipient blocked
// or muted notifies nothing.
func (service *Notification) NotifyRecommend(session data.Session, recipient *model.User, owner *model.User, recommendation *model.Recommendation) error {

	activity := recommendActivity(recipient, owner, recommendation)

	notification := service.newNotification(recipient, model.NotificationTypeRecommend, activity)
	notification.ObjectURL = owner.ActivityPubURL()
	notification.ObjectSummary = plainText(recommendsName(owner))

	return service.notify(session, recipient, activity, &notification)
}

// recommendActivity describes a recommendation as the activity the notification funnel reads: an Add of the
// recipient to the owner's Recommends list.  It never federates; it exists so a local recommendation passes
// through the same Rules, dedup, and channel settings as a remote activity.  Its id is stable per row, so
// saving the same row twice refreshes one Notification.  The actor is embedded and the object is a bare URL,
// so building the notification reads nothing from the network.
func recommendActivity(recipient *model.User, owner *model.User, recommendation *model.Recommendation) streams.Document {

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
		vocab.PropertyID:     owner.ActivityPubURL() + "/recommends/" + recommendation.RecommendationID.Hex(),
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
