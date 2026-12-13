package consumer

import (
	"github.com/EmissarySocial/emissary/service"
	"github.com/benpate/hannibal/sender"
	"github.com/benpate/rosetta/mapof"
	"github.com/benpate/turbine/queue"
)

// Consumer is the primary queue consumer for Emissary.  It handles background tasks that are triggered by the queue.
type Consumer struct {
	serverFactory ServerFactory
	finishFollow  followFinisher

	// Fan-out handlers.  Fields so that a test can see which one a task is routed to.
	fanOut          fanOutHandler
	fanOutWithToken fanOutHandler
}

// fanOutHandler runs a fan-out task (sender.OutboxSendToAllRecipients)
type fanOutHandler func(serverFactory ServerFactory, args mapof.Any) queue.Result

// RULE: Every method of queue.Consumer is required, so a hook whose name or signature drifted
// would fail to compile here rather than quietly never being called.
var _ queue.Consumer = Consumer{}

// New returns a fully initialized Consumer object
func New(serverFactory ServerFactory) Consumer {
	return Consumer{
		serverFactory: serverFactory,
		finishFollow:  followDeliveryFinished(serverFactory),
		fanOut: func(serverFactory ServerFactory, args mapof.Any) queue.Result {
			return WithSender(serverFactory, args, SendToAllRecipients)
		},
		fanOutWithToken: func(serverFactory ServerFactory, args mapof.Any) queue.Result {
			return WithSession(serverFactory, args, SendFollowToAllRecipients)
		},
	}
}

// Run executes a single attempt of a background task.
// Implements the queue.Consumer interface.
func (consumer Consumer) Run(task queue.Task) queue.Result {

	// Unpacked in the switch itself so that the task table below reads the way it did before
	// the queue passed the whole Task
	switch name, args := task.Name, task.Arguments; name {

	case "AddToCollection":
		return WithSession(consumer.serverFactory, args, AddToCollection)

	case "ConnectPushService":
		return WithFollowing(consumer.serverFactory, args, ConnectPushService)

	case "CrawlContext":
		return WithFactory(consumer.serverFactory, args, CrawlContext)

	case "CrawlUpReplyTree":
		return WithFactory(consumer.serverFactory, args, CrawlUpReplyTree)

	case "CrawlDownReplyTree":
		return WithFactory(consumer.serverFactory, args, CrawlDownReplyTree)

	case "DeleteEmptySearchQuery":
		return WithSession(consumer.serverFactory, args, DeleteEmptySearchQuery)

	case "DeleteStream":
		return WithSession(consumer.serverFactory, args, DeleteStream)

	case "Geocode":
		return WithStream(consumer.serverFactory, args, Geocode)

	case "ImportStartup":
		return WithImport(consumer.serverFactory, args, ImportStartup)

	case "ImportItems":
		return WithImport(consumer.serverFactory, args, ImportItems)

	case service.MailingListAddMember:
		return WithSession(consumer.serverFactory, args, MailingListAddMember)

	case service.MailingListRemoveMember:
		return WithSession(consumer.serverFactory, args, MailingListRemoveMember)

	case "MakeStreamArchive":
		return WithStream(consumer.serverFactory, args, MakeStreamArchive)

	case "MoveUser":
		return WithUser(consumer.serverFactory, args, MoveUser)

	case sender.OutboxSendToAllRecipients:

		// A Follow that is tracked carries a token that must not be sent to the remote server
		if args.GetString(service.FollowDeliveryTokenArgument) != "" {
			return consumer.fanOutWithToken(consumer.serverFactory, args)
		}

		return consumer.fanOut(consumer.serverFactory, args)

	case sender.OutboxSendToSingleRecipient:
		return consumer.afterSingleRecipient(task, WithSender(consumer.serverFactory, args, SendToSingleRecipient))

	case service.TaskUndoFollow:
		return WithSession(consumer.serverFactory, args, UndoFollow)

	case "Outbox-Publish":
		return WithSession(consumer.serverFactory, args, OutboxPublish)

	case service.TaskPollUpdate:
		return WithSession(consumer.serverFactory, args, PollUpdate)

	case service.TaskPollClose:
		return WithSession(consumer.serverFactory, args, PollClose)

	case "PollFollowing-Index":
		return WithSession(consumer.serverFactory, args, PollFollowing_Index)

	case "RefreshRemoteProfile":
		return WithFactory(consumer.serverFactory, args, RefreshRemoteProfile)

	case service.TaskRecommendationFollowMove:
		return WithFactory(consumer.serverFactory, args, RecommendationFollowMove)

	case service.TaskVerifyFeatureAuthorization:
		return WithFactory(consumer.serverFactory, args, VerifyFeatureAuthorization)

	case "DiscoverRemoteProfiles":
		return WithFactory(consumer.serverFactory, args, DiscoverRemoteProfiles)

	case "SnapshotBookmark":
		return WithUser(consumer.serverFactory, args, SnapshotBookmark)

	case "ProcessInboxReaction":
		return WithUser(consumer.serverFactory, args, ProcessInboxReaction)

	case service.TaskProcessQuoteRequest:
		return WithUser(consumer.serverFactory, args, ProcessQuoteRequest)

	case service.TaskVerifyQuote:
		return WithUser(consumer.serverFactory, args, VerifyQuote)

	case service.TaskFinishQuoteRevoke:
		return WithUser(consumer.serverFactory, args, FinishQuoteRevoke)

	case "PollFollowing-Record":
		return WithFollowing(consumer.serverFactory, args, PollFollowing_Record)

	case "AppendAccessLog":
		return WithSession(consumer.serverFactory, args, AppendAccessLog)

	case "AppendConversationLog":
		return WithSession(consumer.serverFactory, args, AppendConversationLog)

	case "AppendNotificationLog":
		return WithSession(consumer.serverFactory, args, AppendNotificationLog)

	case "PublishRealtimeMessage":
		return WithFactory(consumer.serverFactory, args, PublishRealtimeMessage)

	case "PurgeActivityStreamCache":
		return PurgeActivityStreamCache(consumer.serverFactory)

	case "PurgeErrors":
		return PurgeErrors(consumer.serverFactory)

	case "PurgeDomeLog":
		return PurgeDomeLog(consumer.serverFactory)

	case "PurgeImports":
		return WithSession(consumer.serverFactory, args, PurgeImports)

	case "PurgeNotifications":
		return WithSession(consumer.serverFactory, args, PurgeNotifications)

	case "PurgeStagedUploads":
		return WithSession(consumer.serverFactory, args, PurgeStagedUploads)

	case "Rule-Cleanup":
		return WithSession(consumer.serverFactory, args, RuleCleanup)

	case "ReceiveActivityPub-Add":
		return WithSession(consumer.serverFactory, args, ReceiveActivityPubAdd)

	case "ReceiveActivityPub-Delete":
		return WithSession(consumer.serverFactory, args, ReceiveActivityPubDelete)

	case "ReceiveActivityPub-Move":
		return WithSession(consumer.serverFactory, args, ReceiveActivityPubMove)

	case service.TaskRelaySubscriptionSync:
		return WithSession(consumer.serverFactory, args, RelaySubscriptionSync)

	case service.TaskRelaySubscriptionSweep:
		return WithSession(consumer.serverFactory, args, RelaySubscriptionSweep)

	case service.TaskTagFanOut:
		return WithSession(consumer.serverFactory, args, TagFollowFanOut)

	case service.TaskTagBackfill:
		return WithFactory(consumer.serverFactory, args, TagFollowBackfill)

	case service.TaskSavedCollectionIndex:
		return WithFactory(consumer.serverFactory, args, SavedCollectionIndex)

	case service.TaskSavedCollectionMember:
		return WithFactory(consumer.serverFactory, args, SavedCollectionMember)

	case service.TaskSavedCollectionReconcile:
		return WithFactory(consumer.serverFactory, args, SavedCollectionReconcile)

	case "ReconcileStripeSubscriptions":
		return WithFactory(consumer.serverFactory, args, ReconcileStripeSubscriptions)

	case "RecycleDomain":
		return WithSession(consumer.serverFactory, args, RecycleDomain)

	case "ReindexActivityStream":
		return WithFactory(consumer.serverFactory, args, ReindexActivityStream)

	case "RepairStripeConnect":
		return WithSession(consumer.serverFactory, args, RepairStripeConnect)

	case "Scheduler":
		return Scheduler(consumer.serverFactory)

	case "ScheduleStartup":
		return ScheduleStartup(consumer.serverFactory)

	case "ScheduleDaily":
		return ScheduleDaily(consumer.serverFactory)

	case "ScheduleHourly":
		return ScheduleHourly(consumer.serverFactory)

	case "SendSearchResult":
		return WithSession(consumer.serverFactory, args, SendSearchResult)

	case service.TaskSearchAuthorConsent:
		return WithSession(consumer.serverFactory, args, SearchAuthorConsent)

	case "SendSearchResult-SearchQuery":
		return WithSession(consumer.serverFactory, args, SendSearchResult_SearchQuery)

	case "SendWebPushNotification":
		return WithSession(consumer.serverFactory, args, SendWebPushNotification)

	case "Shuffle":
		return WithSession(consumer.serverFactory, args, Shuffle)

	case service.TaskSyncStreamSource:
		return WithSession(consumer.serverFactory, args, SyncStreamSource)

	case service.TaskSyncStreamSourceAttachment:
		return WithFactory(consumer.serverFactory, args, SyncStreamSourceAttachment)

	case "syndication.create", "syndication.update", "syndication.delete":
		return StreamSyndicate(name, args)
	}

	return queue.Ignored()
}

// OnPublish is called for every task on its way onto the queue.
// Implements the queue.Consumer interface.
func (consumer Consumer) OnPublish(task *queue.Task) error {
	// No task changes itself on the way onto the queue yet.  This is where the priority table in
	// PreProcessor belongs, once someone decides to turn it on -- see preprocessor.go.
	return nil
}

// OnSuccess is called after an attempt that succeeded.
// Implements the queue.Consumer interface.
func (consumer Consumer) OnSuccess(task queue.Task) error {

	if task.Name == service.TaskSyncStreamSource {
		return syncStreamSourceSucceeded(consumer.serverFactory, task.Arguments)
	}

	// RULE: A Follow's delivery is NOT reported here.  The queue calls OnSuccess for a Requeue (an HTTP 429, with the
	// same Follow coming back later) as well as for a Success, and this hook is not told which.  The Follow is
	// reported from Run instead (afterSingleRecipient), where the result is known.

	// No other task reports its successes yet.
	return nil
}

// OnError is called after an attempt that failed and WILL be tried again.
// Implements the queue.Consumer interface.
func (consumer Consumer) OnError(task queue.Task, err error) error {

	if task.Name == service.TaskSyncStreamSource {
		return syncStreamSourceRetrying(consumer.serverFactory, task.Arguments, err)
	}

	// No other task reports its retries yet.
	return nil
}

// OnFailure is called when a task is abandoned and will NOT be tried again.
// Implements the queue.Consumer interface.
func (consumer Consumer) OnFailure(task queue.Task, err error) error {

	// A Follow the queue has given up on will never arrive, so an Undo no longer has to wait for it
	if task.Name == sender.OutboxSendToSingleRecipient || task.Name == sender.OutboxSendToAllRecipients {
		consumer.settleFollow(task)
		return nil
	}

	if task.Name == service.TaskSyncStreamSource {
		return syncStreamSourceFailed(consumer.serverFactory, task.Arguments, err)
	}

	// No other task reports its abandonment yet.
	return nil
}

// afterSingleRecipient passes on the result of one delivery attempt, and first reports a Follow that the remote
// server took.  Only a real Success counts: a Requeue means the server asked us to come back later, so the Follow
// has not arrived yet, and an Undo released now could beat it.  A task the queue gives up on is reported from
// OnFailure.
func (consumer Consumer) afterSingleRecipient(task queue.Task, result queue.Result) queue.Result {

	if result.Status == queue.ResultStatusSuccess {
		consumer.settleFollow(task)
	}

	return result
}
