package mastodon

import (
	"slices"
	"sync"
	"time"

	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/data"
	"github.com/benpate/data/option"
	"github.com/benpate/derp"
	"github.com/benpate/exp"
	"github.com/benpate/toot"
	"github.com/benpate/toot/object"
	"github.com/benpate/toot/txn"
	"go.mongodb.org/mongo-driver/bson/primitive"
)

// https://docs.joinmastodon.org/methods/notifications/
func GetNotifications(serverFactory *server.Factory) func(model.Authorization, txn.GetNotifications) ([]object.Notification, toot.PageInfo, error) {

	const location = "handler.mastodon.GetNotifications"

	return func(auth model.Authorization, t txn.GetNotifications) ([]object.Notification, toot.PageInfo, error) {

		// Get the Domain factory for this request
		factory, err := serverFactory.ByHostname(t.Host)

		if err != nil {
			return []object.Notification{}, toot.PageInfo{}, derp.Wrap(err, location, "Unrecognized Domain")
		}

		// Get a database session for this request
		session, cancel, err := factory.Session(time.Minute)

		if err != nil {
			return []object.Notification{}, toot.PageInfo{}, derp.Wrap(err, location, "Creating session")
		}

		defer cancel()

		// Query this user's notifications with Mastodon paging.  Only the types that have a Mastodon
		// equivalent are listed (DISLIKE, RECOMMEND, and FEATURE have none), and the unread count reads the same list.
		// FEATURE is Mastodon's added_to_collection in spirit, but that type carries a Collection entity this server
		// cannot build from a remote FeaturedCollection, so it is left out rather than sent half-empty.
		criteria := queryExpressionWithCursors(t, "createDate", notificationCursor(factory, session, auth.UserID)).AndIn("type", mastodonVisibleNotificationTypes())
		criteria = withNotificationTypeFilters(criteria, t.Types, t.ExcludeTypes)

		limit := pageLimit(t.Limit)
		notifications, err := factory.Notification().QueryByUserID(session, auth.UserID, criteria, option.MaxRows(peekLimit(limit)))

		if err != nil {
			return []object.Notification{}, toot.PageInfo{}, derp.Wrap(err, location, "Querying notifications")
		}

		notifications, hasMore := trimPage(notifications, limit, model.Notification.GetRank)

		return notificationsToToots(factory, session, auth, notifications), getPageInfo(notifications, hasMore), nil
	}
}

// GetNotification implements the Mastodon "get notification" endpoint
func GetNotification(serverFactory *server.Factory) func(model.Authorization, txn.GetNotification) (object.Notification, error) {

	const location = "handler.mastodon.GetNotification"

	return func(auth model.Authorization, t txn.GetNotification) (object.Notification, error) {

		factory, err := serverFactory.ByHostname(t.Host)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Unrecognized Domain")
		}

		session, cancel, err := factory.Session(time.Minute)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Creating session")
		}

		defer cancel()

		notificationID, err := primitive.ObjectIDFromHex(t.ID)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Invalid notification ID", t.ID, derp.WithBadRequest())
		}

		// LoadByID is scoped to auth.UserID, so it cannot return another user's notification.
		notification := model.NewNotification()

		if err := factory.Notification().LoadByID(session, auth.UserID, notificationID, &notification); err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Loading notification", t.ID)
		}

		return notificationToToot(factory, session, auth, notification), nil
	}
}

// PostNotifications_Clear implements the Mastodon "clear all notifications" endpoint
func PostNotifications_Clear(serverFactory *server.Factory) func(model.Authorization, txn.PostNotifications_Clear) (object.Notification, error) {

	const location = "handler.mastodon.PostNotifications_Clear"

	return func(auth model.Authorization, t txn.PostNotifications_Clear) (object.Notification, error) {

		factory, err := serverFactory.ByHostname(t.Host)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Unrecognized Domain")
		}

		session, cancel, err := factory.Session(time.Minute)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Creating session")
		}

		defer cancel()

		if err := factory.Notification().DeleteByUserID(session, auth.UserID, "Cleared via Mastodon API"); err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Clearing notifications")
		}

		return object.Notification{}, nil
	}
}

// PostNotification_Dismiss implements the Mastodon "dismiss notification" endpoint
func PostNotification_Dismiss(serverFactory *server.Factory) func(model.Authorization, txn.PostNotification_Dismiss) (object.Notification, error) {

	const location = "handler.mastodon.PostNotification_Dismiss"

	return func(auth model.Authorization, t txn.PostNotification_Dismiss) (object.Notification, error) {

		factory, err := serverFactory.ByHostname(t.Host)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Unrecognized Domain")
		}

		session, cancel, err := factory.Session(time.Minute)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Creating session")
		}

		defer cancel()

		notificationID, err := primitive.ObjectIDFromHex(t.ID)

		if err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Invalid notification ID", t.ID, derp.WithBadRequest())
		}

		// Load (scoped to auth.UserID) then delete, so a user can only dismiss their own notification.
		notification := model.NewNotification()

		if err := factory.Notification().LoadByID(session, auth.UserID, notificationID, &notification); err != nil {

			if derp.IsNotFound(err) {
				return object.Notification{}, nil // Idempotent: already gone.
			}

			return object.Notification{}, derp.Wrap(err, location, "Loading notification", t.ID)
		}

		if err := factory.Notification().Delete(session, &notification, "Dismissed via Mastodon API"); err != nil {
			return object.Notification{}, derp.Wrap(err, location, "Dismissing notification", t.ID)
		}

		return object.Notification{}, nil
	}
}

// https://docs.joinmastodon.org/methods/notifications/#unread-count
func GetNotifications_UnreadCount(serverFactory *server.Factory) func(model.Authorization, txn.GetNotifications_UnreadCount) (object.NotificationsUnreadCount, error) {

	const location = "handler.mastodon.GetNotifications_UnreadCount"

	return func(auth model.Authorization, t txn.GetNotifications_UnreadCount) (object.NotificationsUnreadCount, error) {

		factory, err := serverFactory.ByHostname(t.Host)

		if err != nil {
			return object.NotificationsUnreadCount{}, derp.Wrap(err, location, "Unrecognized Domain")
		}

		session, cancel, err := factory.Session(time.Minute)

		if err != nil {
			return object.NotificationsUnreadCount{}, derp.Wrap(err, location, "Creating session")
		}

		defer cancel()

		// t.Types/t.ExcludeTypes narrow the count the same way they narrow GetNotifications, and a type
		// GetNotifications never lists (DISLIKE, RECOMMEND) is never counted.
		types := unreadCountTypes(t.Types, t.ExcludeTypes)

		// RULE: An empty list counts nothing.  CountUnread reads no types as every type.
		if len(types) == 0 {
			return object.NotificationsUnreadCount{Count: 0}, nil
		}

		count, err := factory.Notification().CountUnread(session, auth.UserID, types...)

		if err != nil {
			return object.NotificationsUnreadCount{}, derp.Wrap(err, location, "Counting unread notifications")
		}

		return object.NotificationsUnreadCount{Count: int(count)}, nil
	}
}

// https://docs.joinmastodon.org/methods/notifications/#get-policy
//
// Always answers "accept" -- Emissary delivers anything that clears block/mute rules, with
// no further classification to filter by.
func GetNotificationPolicy(serverFactory *server.Factory) func(model.Authorization, txn.GetNotificationPolicy) (object.NotificationPolicy, error) {

	return func(auth model.Authorization, t txn.GetNotificationPolicy) (object.NotificationPolicy, error) {

		const accept = "accept"

		return object.NotificationPolicy{
			ForNotFollowing:    accept,
			ForNotFollowers:    accept,
			ForNewAccounts:     accept,
			ForPrivateMentions: accept,
			ForLimitedAccounts: accept,
			ForBots:            accept,
			Summary:            object.NotificationPolicySummary{},
		}, nil
	}
}

// notificationsToToots converts Notifications to their Mastodon form, attaching each one's
// Status concurrently -- a MENTION/DIRECT needs a live remote fetch, and a page can hold several.
func notificationsToToots(factory *service.Factory, session data.Session, auth model.Authorization, notifications []model.Notification) []object.Notification {

	const maxConcurrent = 16

	result := make([]object.Notification, len(notifications))

	var waitGroup sync.WaitGroup
	slots := make(chan struct{}, maxConcurrent)

	for index := range notifications {

		waitGroup.Add(1)
		slots <- struct{}{}

		go func(index int) {
			defer recoverGoroutine("handler.mastodon.notificationsToToots")
			defer waitGroup.Done()
			defer func() { <-slots }()
			result[index] = notificationToToot(factory, session, auth, notifications[index])
		}(index)
	}

	waitGroup.Wait()

	// RULE: drop a status-bearing notification whose post couldn't be fetched, matching Mastodon
	return slices.DeleteFunc(result, func(notification object.Notification) bool {
		return notificationNeedsStatus(notification.Type) && notification.Status == nil
	})
}

// notificationNeedsStatus returns TRUE for notification types whose client rendering
// depends on an attached status.
func notificationNeedsStatus(notificationType string) bool {
	switch notificationType {
	case "mention", "favourite", "reblog", "status", "update", "poll", "quote":
		return true
	}
	return false
}

// notificationToToot converts a single Notification, attaching the Status it's about when
// there is one.
func notificationToToot(factory *service.Factory, session data.Session, auth model.Authorization, notification model.Notification) object.Notification {

	result := notification.Toot(factory.Host())

	// RULE: A follow names a person, not a post, so it never carries a status. Its ObjectURL is the
	// followed account, which would otherwise be loaded as an empty post that clients fail to decode
	if !notificationCarriesStatus(notification) {
		return result
	}

	switch {

	// REPLY/LIKE/DISLIKE/ANNOUNCE always carry a StreamID for one of the recipient's own Streams
	case !notification.StreamID.IsZero():

		stream := model.NewStream()

		if err := factory.Stream().LoadByID(session, notification.StreamID, &stream); err == nil {
			status := tootStream(factory, session, &stream)
			result.Status = &status
		}

	// MENTION/DIRECT have no local Stream; fetch it the same way a profile's posts are
	case notification.ObjectURL != "":

		if status, err := statusForPostURL(factory, session, auth, notification.ObjectURL, "handler.mastodon_notificationToToot"); err == nil {
			result.Status = &status
		}
	}

	return result
}

// notificationCarriesStatus reports whether a Notification's Mastodon form includes the status it is about.
func notificationCarriesStatus(notification model.Notification) bool {
	return notification.Type != model.NotificationTypeFollow
}

// mastodonNotificationTypesToInternal maps Mastodon type names from types[]/exclude_types[]
// to Emissary's internal Notification types. An unrecognized Mastodon type maps to nothing.
func mastodonNotificationTypesToInternal(mastodonTypes []string) []string {

	result := make([]string, 0, len(mastodonTypes)*2)

	for _, mastodonType := range mastodonTypes {

		switch mastodonType {

		case "mention":
			result = append(result, model.NotificationTypeDirect, model.NotificationTypeMention, model.NotificationTypeReply)

		case "favourite":
			result = append(result, model.NotificationTypeLike)

		case "reblog":
			result = append(result, model.NotificationTypeAnnounce)

		case "follow":
			result = append(result, model.NotificationTypeFollow)

		case "poll":
			result = append(result, model.NotificationTypePoll)

		case "quote":
			result = append(result, model.NotificationTypeQuote)
		}
	}

	return result
}

// withNotificationTypeFilters applies GetNotifications' optional types/exclude_types filters
// to a query expression already built by queryExpression.
func withNotificationTypeFilters(criteria exp.Expression, types []string, excludeTypes []string) exp.Expression {

	if len(types) > 0 {
		criteria = criteria.AndIn("type", mastodonNotificationTypesToInternal(types))
	}

	if len(excludeTypes) > 0 {
		criteria = criteria.AndNotIn("type", mastodonNotificationTypesToInternal(excludeTypes))
	}

	return criteria
}

// mastodonVisibleNotificationTypes returns the internal Notification types the Mastodon API lists.  Every
// other type (DISLIKE, RECOMMEND, FEATURE, and any added later) has no Mastodon equivalent and is neither listed nor
// counted, so a client never shows an unread badge for a notification it cannot fetch.
func mastodonVisibleNotificationTypes() []string {
	return []string{
		model.NotificationTypeDirect,
		model.NotificationTypeMention,
		model.NotificationTypeReply,
		model.NotificationTypeLike,
		model.NotificationTypeAnnounce,
		model.NotificationTypeFollow,
		model.NotificationTypePoll,
		model.NotificationTypeQuote,
	}
}

// unreadCountTypes builds CountUnread's type filter, always as an explicit list of the types the Mastodon
// API lists: types[] narrows it, and exclude_types[] removes from it.  An empty result means nothing is
// counted, never everything.
func unreadCountTypes(types []string, excludeTypes []string) []string {

	result := mastodonVisibleNotificationTypes()

	if len(types) > 0 {
		included := mastodonNotificationTypesToInternal(types)
		result = slices.DeleteFunc(result, func(t string) bool {
			return !slices.Contains(included, t)
		})
	}

	if len(excludeTypes) > 0 {
		excluded := mastodonNotificationTypesToInternal(excludeTypes)
		result = slices.DeleteFunc(result, func(t string) bool {
			return slices.Contains(excluded, t)
		})
	}

	return result
}

// notificationCursor resolves a notification ID used as a paging cursor into its createDate
func notificationCursor(factory *service.Factory, session data.Session, userID primitive.ObjectID) cursorResolver {
	return func(id primitive.ObjectID) (int64, bool) {

		notification := model.NewNotification()

		if err := factory.Notification().LoadByID(session, userID, id, &notification); err != nil {
			return 0, false
		}

		return notification.CreateDate, true
	}
}
