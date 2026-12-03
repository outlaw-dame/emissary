package service

import (
	"github.com/EmissarySocial/emissary/model"
	"github.com/benpate/data"
	"github.com/benpate/hannibal/streams"
)

// NotifyFeature tells a local User that another server's account added them to a FeaturedCollection (FEP-7aa9),
// after their consent was given.  The activity is the FeatureRequest that was accepted, so the notification is
// deduplicated per request, and the recipient's Rules apply to its actor as they do to any inbound activity.  It
// surfaces through the RECOMMEND channel.  Nothing is fetched: the collection is named by its id alone.
func (service *Notification) NotifyFeature(session data.Session, recipient *model.User, activity streams.Document, collectionID string) error {

	notification := service.newNotification(recipient, model.NotificationTypeFeature, activity)
	notification.ObjectURL = collectionID

	return service.notify(session, recipient, activity, &notification)
}

// NotifyQuote tells a local author that someone quoted one of their Streams, after their policy approved it:
// a FEP-044f QuoteRequest that minted a stamp, or an FEP-dd4b Announce with commentary.  The activity is the
// request (or the Announce), so the notification is deduplicated per quote, and the author's Rules apply to its
// actor as they do to any inbound activity.  Its object is the quote post, which is what Mastodon's `quote`
// notification shows as its status, so it carries no StreamID.  It surfaces through the QUOTE channel.
func (service *Notification) NotifyQuote(session data.Session, recipient *model.User, activity streams.Document, quotePost streams.Document, stream *model.Stream) error {

	notification := service.newNotification(recipient, model.NotificationTypeQuote, activity)
	notification.ObjectURL = quotePost.ID()
	notification.ObjectSummary = objectSummary(quotePost)
	notification.InReplyTo = stream.ActivityPubURL()

	return service.notify(session, recipient, activity, &notification)
}
