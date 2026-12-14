package consumer

import (
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/turbine/queue"
)

// PreProcessor defines global rules for all tasks in the system
func PreProcessor(task *queue.Task) error {

	// If the priority has already been set, then leave it alone
	if task.Priority != -1 {
		return nil
	}

	switch task.Name {

	///////////////////////////////////////////////////
	// Tasks with priority <= 32 are executed
	// immediately IF the queue is not already busy

	// (8) User-Facing Tasks that affect UX
	case "ConnectPushService":
		task.Priority = 8

	// (16) Realtime User Notifications
	case "ImportStartup":
		task.Priority = 16

	// Outbox-Publish is the follower fan-out (F2). It is cheap (DB reads + enqueue, no HTTP),
	// so it runs promptly post-commit — preserving the old synchronous fan-out timing — while the
	// per-recipient Outbox:SendToSingleRecipient deliveries it enqueues stay background (256 below).
	case "Outbox-Publish":
		task.Priority = 16

	case "SendSearchResult":
		task.Priority = 16

	case "SendSearchResult-SearchQuery":
		task.Priority = 16

	case "ReceiveActivityPub-Move":
		task.Priority = 16

	case "SendWebPushNotification":
		task.Priority = 16

	// A post the User just saved: one fetch, usually from the cache, so the Saved list can show it
	case "SnapshotBookmark":
		task.Priority = 16

	// A Like, Dislike, or Announce that a User's inbox accepted: one fetch of the reacted-to post,
	// then its response count and the newsfeed.  The inbox answered the sender without waiting for it.
	case "ProcessInboxReaction":
		task.Priority = 16

	// A QuoteRequest that a User's inbox accepted (FEP-044f): one fetch of the quote post, then an Accept or
	// Reject.  The quoter's server waits for the answer before it shows the quote as approved.  Signed per
	// request, so it waits for the storage poller.
	case service.TaskProcessQuoteRequest:
		task.Priority = 16

	// A quote in a User's newsfeed (FEP-044f or FEP-dd4b): one or two fetches, usually from the cache.  Until
	// it runs the quote shows as pending, without the quoted post.  Signed per item, so it waits in storage.
	case service.TaskVerifyQuote:
		task.Priority = 32

	// The rest of a quote revocation that failed partway.  Signed per stamp, so it waits in storage.
	case service.TaskFinishQuoteRevoke:
		task.Priority = 16

	// Every StreamSource sync runs here, whether Sync Now or a webhook asked for it.  The priority
	// alone does not make one immediate: turbine will not run a SIGNED task from memory, so a
	// webhook's deduplicated task still waits for the storage poller.
	case service.TaskSyncStreamSource:
		task.Priority = 16

	// A file linked from a synchronized source.  Signed per attachment, so it waits for the
	// storage poller as a webhook sync does.
	case service.TaskSyncStreamSourceAttachment:
		task.Priority = 16

	// A newly followed hashtag fills the User's feed while they watch (onboarding).  Unsigned, so
	// it may run at once from memory.
	case service.TaskTagBackfill:
		task.Priority = 16

	// A post a relay or followed source just delivered, for its tag followers.  Signed per post,
	// so it waits for the storage poller.
	case service.TaskTagFanOut:
		task.Priority = 16

	// (32) User-Affecting Tasks That Should Complete Very Quickly

	///////////////////////////////////////////////////
	// Tasks below this line are ALWAYS written to the
	// database, and are NOT executed immediately

	// (64) User Facing but Low Priority Tasks
	case "Geocode":
		task.Priority = 64

	case "ImportItem":
		task.Priority = 64

	// A candidate account a directory suggested: one actor fetch and two small collections.  Never
	// user-facing, and a crawl queues many, so it always waits in storage.
	case "RefreshRemoteProfile":
		task.Priority = 64

	case "ReceiveActivityPub-Add":
		task.Priority = 64

	// One fetch of the FeatureAuthorization a remote account's Accept names (FEP-7aa9).  A few minutes late
	// only delays when a Recommends row starts federating.
	case service.TaskVerifyFeatureAuthorization:
		task.Priority = 64

	// A relay subscription following its demand: one signed GET and a queued Follow or Undo
	case service.TaskRelaySubscriptionSync:
		task.Priority = 64

	case "RepairStripeConnect", "ReconcileStripeSubscriptions":
		task.Priority = 64

	// Removing a User's posts from search after they turn off `isIndexable`.  Signed, so it always
	// waits in storage; search reads consent at query time meanwhile.
	case service.TaskSearchAuthorConsent:
		task.Priority = 64

	// A poll's new counts or its close.  Both are delayed and signed, so they always wait in storage;
	// voters see the result on their next look, a minute late at most.
	case service.TaskPollUpdate, service.TaskPollClose:
		task.Priority = 64

	// (256) Background Notifications
	// The mailing-list sync is one HTTP call per follower against the User's own Mailchimp
	// quota. It is never user-facing, and a minute late costs nothing.
	case service.MailingListAddMember, service.MailingListRemoveMember:
		task.Priority = 256

	case "MakeStreamArchive":
		task.Priority = 256

	case "Outbox:SendToAllRecipients":
		task.Priority = 256

	case "Outbox:SendToSingleRecipient":
		task.Priority = 256

	case "syndication.create", "syndication.update", "syndication.delete":
		task.Priority = 256

	// (512) System Tasks that should happen mostly on time
	case "DeleteStream":
		task.Priority = 512

	case "PollFollowing-Index":
		task.Priority = 512

	case "PollFollowing-Record":
		task.Priority = 512

	case service.TaskRelaySubscriptionSweep:
		task.Priority = 512

	// Saved Collections' members: the sweep that picks who is due, one outbox read for each, and the cleanup
	// after a member leaves a list.  All are signed, so they wait in storage, and one that runs minutes late
	// costs nothing.
	case service.TaskSavedCollectionIndex, service.TaskSavedCollectionMember, service.TaskSavedCollectionReconcile:
		task.Priority = 512

	// An account on Recommends lists moved.  Signed, so it waits in storage; the old row is hidden as
	// ineligible until it runs, so a few minutes late costs nothing.
	case service.TaskRecommendationFollowMove:
		task.Priority = 512

	case "ReindexActivityStream":
		task.Priority = 512

	case "Scheduler":
		task.Priority = 512

	case "ScheduleStartup":
		task.Priority = 512

	case "ScheduleDaily":
		task.Priority = 512

	case "ScheduleHourly":
		task.Priority = 512

	case "Shuffle":
		task.Priority = 512

	case "ReceiveActivityPub-Delete":
		task.Priority = 512

	// 1024: Daily/Hourly Tasks that can happen whenever it's convenient
	case "DeleteEmptySearchQuery":
		task.Priority = 1024

	case "PurgeActivityStreamCache":
		task.Priority = 1024

	case "PurgeErrors":
		task.Priority = 1024

	case "PurgeDomeLog":
		task.Priority = 1024

	case "PurgeNotifications":
		task.Priority = 1024

	case "PurgeStagedUploads":
		task.Priority = 1024

	case "DiscoverRemoteProfiles":
		task.Priority = 1024

	case "RecycleDomain":
		task.Priority = 1024
	}

	return nil
}
