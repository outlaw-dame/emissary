package mastodon

import (
	"testing"

	"github.com/EmissarySocial/emissary/model"
	"github.com/stretchr/testify/require"
)

// TestNotificationCarriesStatus confirms follows never carry a status while post notifications do.
func TestNotificationCarriesStatus(t *testing.T) {

	follow := model.NewNotification()
	follow.Type = model.NotificationTypeFollow
	require.False(t, notificationCarriesStatus(follow), "a follow is about a person, not a post")

	for _, kind := range []string{model.NotificationTypeMention, model.NotificationTypeReply, model.NotificationTypeDirect, model.NotificationTypeLike, model.NotificationTypeAnnounce} {
		notification := model.NewNotification()
		notification.Type = kind
		require.True(t, notificationCarriesStatus(notification), kind)
	}
}

// TestUnreadCountTypes confirms the unread count never reaches a type the notifications list leaves out,
// with or without a filter, and that a filter matching nothing counts nothing rather than everything.
func TestUnreadCountTypes(t *testing.T) {

	visible := mastodonVisibleNotificationTypes()

	// No filter: every listed type, and nothing else
	all := unreadCountTypes(nil, nil)
	require.ElementsMatch(t, visible, all)
	require.NotContains(t, all, model.NotificationTypeRecommend)
	require.NotContains(t, all, model.NotificationTypeDislike)
	require.NotContains(t, all, model.NotificationTypeFeature)

	// types[] narrows
	require.ElementsMatch(t, []string{model.NotificationTypeFollow}, unreadCountTypes([]string{"follow"}, nil))
	require.ElementsMatch(t, []string{model.NotificationTypeDirect, model.NotificationTypeMention, model.NotificationTypeReply}, unreadCountTypes([]string{"mention"}, nil))

	// exclude_types[] removes, and still never adds an unlisted type
	excluded := unreadCountTypes(nil, []string{"favourite", "reblog"})
	require.ElementsMatch(t, []string{model.NotificationTypeDirect, model.NotificationTypeMention, model.NotificationTypeReply, model.NotificationTypeFollow, model.NotificationTypePoll, model.NotificationTypeQuote}, excluded)
	require.ElementsMatch(t, []string{model.NotificationTypeQuote}, unreadCountTypes([]string{"quote"}, nil))
	require.NotContains(t, excluded, model.NotificationTypeRecommend)

	// A filter that names no listed type counts nothing
	require.Empty(t, unreadCountTypes([]string{"admin.sign_up"}, nil))
	require.Empty(t, unreadCountTypes([]string{"follow"}, []string{"follow"}))

	// The list is a fresh slice each time, so trimming one result never changes the next
	trimmed := unreadCountTypes([]string{"follow"}, nil)
	require.Len(t, trimmed, 1)
	require.ElementsMatch(t, visible, mastodonVisibleNotificationTypes())
}
