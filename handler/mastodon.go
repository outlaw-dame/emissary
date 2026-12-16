package handler

import (
	"github.com/EmissarySocial/emissary/handler/mastodon"
	"github.com/EmissarySocial/emissary/model"
	"github.com/EmissarySocial/emissary/server"
	"github.com/benpate/toot"
	"github.com/labstack/echo/v4"
)

// Mastodon wires every Emissary handler into the toot API, which serves the Mastodon-compatible REST endpoints
func Mastodon(serverFactory *server.Factory) toot.API[model.Authorization] {

	return toot.API[model.Authorization]{
		Authorize: mastodon.Authorizer(serverFactory),

		// https://docs.joinmastodon.org/methods/accounts/
		PostAccount:                     mastodon.PostAccount(serverFactory),
		GetAccount_VerifyCredentials:    mastodon.GetAccount_VerifyCredentials(serverFactory),
		PatchAccount_UpdateCredentials:  mastodon.PatchAccount_UpdateCredentials(serverFactory),
		GetAccounts:                     mastodon.GetAccounts(serverFactory),
		GetAccount:                      mastodon.GetAccount(serverFactory),
		GetAccount_Statuses:             mastodon.GetAccount_Statuses(serverFactory),
		GetAccount_Lists:                mastodon.GetAccount_Lists(serverFactory),
		PostAccount_RemoveFromFollowers: mastodon.PostAccount_RemoveFromFollowers(serverFactory),
		GetAccount_Followers:            mastodon.GetAccount_Followers(serverFactory),
		GetAccount_Following:            mastodon.GetAccount_Following(serverFactory),
		GetAccount_FeaturedTags:         mastodon.GetAccount_FeaturedTags(serverFactory),
		GetAccount_Endorsements:         mastodon.GetAccount_Endorsements(serverFactory),
		PostAccount_Follow:              mastodon.PostAccount_Follow(serverFactory),
		PostAccount_Unfollow:            mastodon.PostAccount_Unfollow(serverFactory),
		PostAccount_Block:               mastodon.PostAccount_Block(serverFactory),
		PostAccount_Unblock:             mastodon.PostAccount_Unblock(serverFactory),
		PostAccount_Mute:                mastodon.PostAccount_Mute(serverFactory),
		PostAccount_Unmute:              mastodon.PostAccount_Unmute(serverFactory),
		PostAccount_Pin:                 mastodon.PostAccount_Pin(serverFactory),
		PostAccount_Unpin:               mastodon.PostAccount_Unpin(serverFactory),
		PostAccount_Note:                mastodon.PostAccount_Note(serverFactory),
		GetAccount_Relationships:        mastodon.GetAccount_Relationships(serverFactory),
		GetAccount_FamiliarFollowers:    mastodon.GetAccount_FamiliarFollowers(serverFactory),
		GetAccount_Search:               mastodon.GetAccount_Search(serverFactory),
		GetAccount_Lookup:               mastodon.GetAccount_Lookup(serverFactory),

		// https://docs.joinmastodon.org/methods/announcements/
		GetAnnouncements:            mastodon.GetAnnouncements(serverFactory),
		PostAnnouncement_Dismiss:    mastodon.PostAnnouncement_Dismiss(serverFactory),
		PutAnnouncement_Reaction:    mastodon.PutAnnouncement_Reaction(serverFactory),
		DeleteAnnouncement_Reaction: mastodon.DeleteAnnouncement_Reaction(serverFactory),

		// https://docs.joinmastodon.org/methods/apps/
		PostApplication:                  mastodon.PostApplication(serverFactory),
		GetApplication_VerifyCredentials: mastodon.GetApplication_VerifyCredentials(serverFactory),

		// https://docs.joinmastodon.org/methods/rules/
		GetBlocks: mastodon.GetBlocks(serverFactory),

		// https://docs.joinmastodon.org/methods/bookmarks/
		GetBookmarks: mastodon.GetBookmarks(serverFactory),

		// https://docs.joinmastodon.org/methods/conversations/
		GetConversations:     mastodon.GetConversations(serverFactory),
		DeleteConversation:   mastodon.DeleteConversation(serverFactory),
		PostConversationRead: mastodon.PostConversationRead(serverFactory),

		// https://docs.joinmastodon.org/methods/custom_emojis/
		GetCustomEmojis: mastodon.GetCustomEmojis(serverFactory),

		// https://docs.joinmastodon.org/methods/directory/
		GetDirectory: mastodon.GetDirectory(serverFactory),

		// https://docs.joinmastodon.org/methods/domain_rules/
		GetDomainBlocks:   mastodon.GetDomainBlocks(serverFactory),
		PostDomainBlock:   mastodon.PostDomainBlock(serverFactory),
		DeleteDomainBlock: mastodon.DeleteDomainBlock(serverFactory),

		// https://docs.joinmastodon.org/methods/emails/
		PostEmailConfirmation: mastodon.PostEmailConfirmation(serverFactory),

		// https://docs.joinmastodon.org/methods/endorsements/
		GetEndorsements: mastodon.GetEndorsements(serverFactory),

		// https://docs.joinmastodon.org/methods/favourites/
		GetFavourites: mastodon.GetFavourites(serverFactory),

		// https://docs.joinmastodon.org/methods/featured_tags/
		GetFeaturedTags:             mastodon.GetFeaturedTags(serverFactory),
		PostFeaturedTag:             mastodon.PostFeaturedTag(serverFactory),
		DeleteFeaturedTag:           mastodon.DeleteFeaturedTag(serverFactory),
		GetFeaturedTags_Suggestions: mastodon.GetFeaturedTags_Suggestions(serverFactory),

		// https://docs.joinmastodon.org/methods/filters/
		GetFilters:           mastodon.GetFilters(serverFactory),
		GetFilter:            mastodon.GetFilter(serverFactory),
		PostFilter:           mastodon.PostFilter(serverFactory),
		PutFilter:            mastodon.PutFilter(serverFactory),
		DeleteFilter:         mastodon.DeleteFilter(serverFactory),
		GetFilter_Keywords:   mastodon.GetFilter_Keywords(serverFactory),
		PostFilter_Keyword:   mastodon.PostFilter_Keyword(serverFactory),
		GetFilter_Keyword:    mastodon.GetFilter_Keyword(serverFactory),
		PutFilter_Keyword:    mastodon.PutFilter_Keyword(serverFactory),
		DeleteFilter_Keyword: mastodon.DeleteFilter_Keyword(serverFactory),
		GetFilter_Statuses:   mastodon.GetFilter_Statuses(serverFactory),
		PostFilter_Status:    mastodon.PostFilter_Status(serverFactory),
		GetFilter_Status:     mastodon.GetFilter_Status(serverFactory),
		DeleteFilter_Status:  mastodon.DeleteFilter_Status(serverFactory),
		GetFilters_V1:        mastodon.GetFilters_V1(serverFactory),
		GetFilter_V1:         mastodon.GetFilter_V1(serverFactory),
		PostFilter_V1:        mastodon.PostFilter_V1(serverFactory),
		PutFilter_V1:         mastodon.PutFilter_V1(serverFactory),
		DeleteFilter_V1:      mastodon.DeleteFilter_V1(serverFactory),

		// https://docs.joinmastodon.org/methods/follow_requests/
		GetFollowRequests:           mastodon.GetFollowRequests(serverFactory),
		PostFollowRequest_Authorize: mastodon.PostFollowRequest_Authorize(serverFactory),
		PostFollowRequest_Reject:    mastodon.PostFollowRequest_Reject(serverFactory),

		// https://docs.joinmastodon.org/methods/followed_tags/
		GetFollowedTags: mastodon.GetFollowedTags(serverFactory),

		// https://docs.joinmastodon.org/methods/instance/
		GetInstance:                     mastodon.GetInstance(serverFactory),
		GetInstance_Peers:               mastodon.GetInstance_Peers(serverFactory),
		GetInstance_Activity:            mastodon.GetInstance_Activity(serverFactory),
		GetInstance_Rules:               mastodon.GetInstance_Rules(serverFactory),
		GetInstance_DomainBlocks:        mastodon.GetInstance_DomainBlocks(serverFactory),
		GetInstance_ExtendedDescription: mastodon.GetInstance_ExtendedDescription(serverFactory),
		GetInstance_V1:                  mastodon.GetInstance_V1(serverFactory),

		// https://docs.joinmastodon.org/methods/lists/
		GetLists:            mastodon.GetLists(serverFactory),
		GetList:             mastodon.GetList(serverFactory),
		PostList:            mastodon.PostList(serverFactory),
		PutList:             mastodon.PutList(serverFactory),
		DeleteList:          mastodon.DeleteList(serverFactory),
		GetList_Accounts:    mastodon.GetList_Accounts(serverFactory),
		PostList_Accounts:   mastodon.PostList_Accounts(serverFactory),
		DeleteList_Accounts: mastodon.DeleteList_Accounts(serverFactory),

		// https://docs.joinmastodon.org/methods/markers/
		GetMarkers: mastodon.GetMarkers(serverFactory),
		PostMarker: mastodon.PostMarker(serverFactory),

		// https://docs.joinmastodon.org/methods/media/
		PostMedia: mastodon.PostMedia(serverFactory),
		GetMedia:  mastodon.GetMedia(serverFactory),
		PutMedia:  mastodon.PutMedia(serverFactory),

		// https://docs.joinmastodon.org/methods/mutes/
		GetMutes: mastodon.GetMutes(serverFactory),

		// https://docs.joinmastodon.org/methods/notifications/
		GetNotifications:                 mastodon.GetNotifications(serverFactory),
		GetNotification:                  mastodon.GetNotification(serverFactory),
		GetNotificationRequests:          mastodon.GetNotificationRequests(serverFactory),
		PostNotificationRequest_Accept:   mastodon.PostNotificationRequest_Accept(serverFactory),
		PostNotificationRequest_Dismiss:  mastodon.PostNotificationRequest_Dismiss(serverFactory),
		PostNotificationRequests_Accept:  mastodon.PostNotificationRequests_Accept(serverFactory),
		PostNotificationRequests_Dismiss: mastodon.PostNotificationRequests_Dismiss(serverFactory),
		PostNotifications_Clear:          mastodon.PostNotifications_Clear(serverFactory),
		PostNotification_Dismiss:         mastodon.PostNotification_Dismiss(serverFactory),
		GetNotifications_UnreadCount:     mastodon.GetNotifications_UnreadCount(serverFactory),
		GetNotificationPolicy:            mastodon.GetNotificationPolicy(serverFactory),

		// https://docs.joinmastodon.org/methods/oauth/
		// GetOAuth_Authorize: mastodon.GetOAuth_Authorize(serverFactory),
		// PostOAuth_Token:    mastodon.PostOAuth_Token(serverFactory),
		// PostOAuth_Revoke:   mastodon.PostOAuth_Revoke(serverFactory),

		// https://docs.joinmastodon.org/methods/oembed/
		GetOEmbed: mastodon.GetOEmbed(serverFactory),

		// https://docs.joinmastodon.org/methods/polls/
		// GetPoll and PostPoll_Votes are left nil, so toot-echo registers neither: toot declares them
		// as answering a list, and Mastodon answers one Poll.  server.go registers
		// mastodon.GetPollHandler and mastodon.PostPollVotesHandler instead.

		// https://docs.joinmastodon.org/methods/preferences/
		GetPreferences: mastodon.GetPreferences(serverFactory),

		// https://docs.joinmastodon.org/methods/profile/
		DeleteProfile_Avatar: mastodon.DeleteProfile_Avatar(serverFactory),
		DeleteProfile_Header: mastodon.DeleteProfile_Header(serverFactory),

		// https://docs.joinmastodon.org/methods/push/
		PostPushSubscription:   mastodon.PostPushSubscription(serverFactory),
		GetPushSubscription:    mastodon.GetPushSubscription(serverFactory),
		PutPushSubscription:    mastodon.PutPushSubscription(serverFactory),
		DeletePushSubscription: mastodon.DeletePushSubscription(serverFactory),

		// https://docs.joinmastodon.org/methods/reports/
		PostReport: mastodon.PostReport(serverFactory),

		// https://docs.joinmastodon.org/methods/scheduled_statuses/
		GetScheduledStatuses:  mastodon.GetScheduledStatuses(serverFactory),
		GetScheduledStatus:    mastodon.GetScheduledStatus(serverFactory),
		PutScheduledStatus:    mastodon.PutScheduledStatus(serverFactory),
		DeleteScheduledStatus: mastodon.DeleteScheduledStatus(serverFactory),

		// https://docs.joinmastodon.org/methods/search/
		GetSearch: mastodon.GetSearch(serverFactory),

		// https://docs.joinmastodon.org/methods/statuses/#create
		PostStatus:             mastodon.PostStatus(serverFactory),
		GetStatus:              mastodon.GetStatus(serverFactory),
		DeleteStatus:           mastodon.DeleteStatus(serverFactory),
		GetStatus_Context:      mastodon.GetStatus_Context(serverFactory),
		PostStatus_Translate:   mastodon.PostStatus_Translate(serverFactory),
		GetStatus_RebloggedBy:  mastodon.GetStatus_RebloggedBy(serverFactory),
		GetStatus_FavouritedBy: mastodon.GetStatus_FavouritedBy(serverFactory),
		PostStatus_Favourite:   mastodon.PostStatus_Favourite(serverFactory),
		PostStatus_Unfavourite: mastodon.PostStatus_Unfavourite(serverFactory),
		PostStatus_Reblog:      mastodon.PostStatus_Reblog(serverFactory),
		PostStatus_Unreblog:    mastodon.PostStatus_Unreblog(serverFactory),
		PostStatus_Bookmark:    mastodon.PostStatus_Bookmark(serverFactory),
		PostStatus_Unbookmark:  mastodon.PostStatus_Unbookmark(serverFactory),
		PostStatus_Mute:        mastodon.PostStatus_Mute(serverFactory),
		PostStatus_Unmute:      mastodon.PostStatus_Unmute(serverFactory),
		PostStatus_Pin:         mastodon.PostStatus_Pin(serverFactory),
		PostStatus_Unpin:       mastodon.PostStatus_Unpin(serverFactory),
		PutStatus:              mastodon.PutStatus(serverFactory),
		GetStatus_History:      mastodon.GetStatus_History(serverFactory),
		GetStatus_Source:       mastodon.GetStatus_Source(serverFactory),

		// https://docs.joinmastodon.org/methods/collections/
		// GetCollection and GetAccount_Collections are left nil on purpose, so toot-echo registers neither: toot's
		// Collection cannot write `tag`, `url`, `description`, or `language` as null, as Mastodon does.
		// MastodonCollection and MastodonAccountCollections serve them (server.go).

		// https://docs.joinmastodon.org/methods/suggestions/
		// GetSuggestions and DeleteSuggestion are left nil on purpose, so toot-echo registers neither: toot's
		// Suggestion has no `sources`, and toot's scope for a dismissal is `read` where Mastodon requires
		// `write` or `write:accounts`.  MastodonSuggestionsV2 and MastodonDeleteSuggestion serve them (server.go).

		// https://docs.joinmastodon.org/methods/tags/
		GetTag:           mastodon.GetTag(serverFactory),
		PostTag_Follow:   mastodon.PostTag_Follow(serverFactory),
		PostTag_Unfollow: mastodon.PostTag_Unfollow(serverFactory),

		// https://docs.joinmastodon.org/methods/timelines/
		GetTimeline_Public:  mastodon.GetTimeline_Public(serverFactory),
		GetTimeline_Hashtag: mastodon.GetTimeline_Hashtag(serverFactory),
		GetTimeline_Home:    mastodon.GetTimeline_Home(serverFactory),
		GetTimeline_List:    mastodon.GetTimeline_List(serverFactory),

		// https://docs.joinmastodon.org/methods/trends/
		GetTrends:          mastodon.GetTrends(serverFactory),
		GetTrends_Statuses: mastodon.GetTrends_Statuses(serverFactory),
		GetTrends_Links:    mastodon.GetTrends_Links(serverFactory),
	}
}

// MastodonStreaming returns the Mastodon streaming websocket handler (not in toot)
func MastodonStreaming(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetStreaming(serverFactory)
}

// MastodonSuggestionsV2 returns the Mastodon follow-suggestions handler, whose Suggestions carry `sources` and
// Emissary's extension (not in toot, whose Suggestion has only `source`)
func MastodonSuggestionsV2(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetSuggestionsV2(serverFactory)
}

// MastodonDeleteSuggestion returns the follow-suggestion dismissal handler, which requires a write scope (not in toot)
func MastodonDeleteSuggestion(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.DeleteSuggestion(serverFactory)
}

// MastodonCollection returns the handler for one Collection (a publication's Recommends list), not in toot
func MastodonCollection(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetCollectionHandler(serverFactory)
}

// MastodonAccountCollections returns the handler for the Collections an account keeps, not in toot
func MastodonAccountCollections(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetAccountCollectionsHandler(serverFactory)
}

// MastodonStarterPacks returns the handler for Emissary's starter packs: Recommends lists whose topics match the
// hashtags the User follows (not in Mastodon, which has no way to list Collections by topic)
func MastodonStarterPacks(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetStarterPacks(serverFactory)
}

// MastodonCredits returns the handler for Emissary's credits: the data sources this server uses and their
// licenses, for a credits page in a client's Settings (not in Mastodon)
func MastodonCredits(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetCredits(serverFactory)
}

// MastodonSaveCollection returns the handler that saves a Collection for the token's User (not in Mastodon)
func MastodonSaveCollection(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.PostSaveCollection(serverFactory)
}

// MastodonUnsaveCollection returns the handler that removes the token's User's save of a Collection (not in Mastodon)
func MastodonUnsaveCollection(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.PostUnsaveCollection(serverFactory)
}

// MastodonSavedCollections returns the handler that lists the Collections the token's User saved (not in Mastodon)
func MastodonSavedCollections(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetSavedCollections(serverFactory)
}

// MastodonEmissaryHomeTimeline returns the handler for the home timeline that names the saved Collection behind
// each post (not in Mastodon, whose Status has no field for it)
func MastodonEmissaryHomeTimeline(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetEmissaryTimeline_Home(serverFactory)
}

// MastodonEmissaryForYouTimeline returns the handler for the For You timeline: the posts the User chose to
// follow that Subscriptions leaves out, each with the reason it is there (not in Mastodon)
func MastodonEmissaryForYouTimeline(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetEmissaryTimeline_ForYou(serverFactory)
}

// MastodonEmissaryPreferences returns the handler that reads the User's reading languages and regions
// (not in Mastodon, whose chosen_languages has no API)
func MastodonEmissaryPreferences(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetEmissaryPreferences(serverFactory)
}

// MastodonUpdateEmissaryPreferences returns the handler that sets the User's reading languages and regions
func MastodonUpdateEmissaryPreferences(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.PatchEmissaryPreferences(serverFactory)
}

// MastodonUpdateCredentialsPreferences returns the middleware that reads Emissary's `emissary[languages]` and
// `emissary[regions]` extension on Mastodon's update_credentials before toot-echo handles it
func MastodonUpdateCredentialsPreferences(serverFactory *server.Factory) echo.MiddlewareFunc {
	return mastodon.UpdateCredentialsPreferences(serverFactory)
}

// MastodonRequestedBy returns the middleware that adds `requested_by` to every Relationship the API returns
// (toot's Relationship has no field for it)
func MastodonRequestedBy(serverFactory *server.Factory) echo.MiddlewareFunc {
	return mastodon.RequestedBy(serverFactory)
}

// MastodonSuggestionsV1 returns the deprecated v1 follow-suggestions handler, a plain list of Accounts (not in toot)
func MastodonSuggestionsV1(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetSuggestionsV1(serverFactory)
}

// MastodonTrendsTags returns the Mastodon trending-tags handler, which lists featured tags (not in toot)
func MastodonTrendsTags(serverFactory *server.Factory) echo.HandlerFunc {
	return mastodon.GetTrends_Tags(serverFactory)
}
