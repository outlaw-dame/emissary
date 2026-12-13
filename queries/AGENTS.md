# queries — Notes for AI Agents

Custom MongoDB queries that don't fit the [service](../service/AGENTS.md) layer's standard CRUD — see [README.md](README.md). [upgrades](upgrades/) holds the per-version data migrations, [sync](sync/) holds index definitions plus the reconcile passes that make them buildable. Repo-wide rules, including the upgrade-slot rule this package enforces, are in [../AGENTS.md](../AGENTS.md).

## Every change stream runs inside `changeWatcher`, and only cancellation stops it

A MongoDB change stream ends with `Next() == false` and `Err() == nil` when the server closes it (an `invalidate`, from a dropped or renamed collection), and the driver never reopens it. A bare `for cs.Next(ctx)` loop therefore dies without a word, and that server misses every later change until it restarts. [watch.go](watch.go) reopens with backoff, resumes with `SetStartAfter` (the only resume option that survives an `invalidate`), drops a token the server refuses, and runs `onOpen` on every open to catch up on missed events. Every new watcher must use it.

Because the loop never ends on its own, whoever owns the context owns its lifetime. Domain factories start their watchers on the refresh context, and a dropped factory must be closed with `service.Factory.Close`, which cancels it (`server.removeDomain` does this), or its watchers run for the life of the process against a domain nobody serves.

## The realtime watchers see inserts and replacements, never `$set`

`WatchNotificationLog` is the exception: its appends are `$set`/`$push` updates, so it sets the watcher's `onKey`, which hands over each event's `documentKey` (every insert, update, replace, and delete carries one) instead of a document. The log's `_id` is the User's ID, which is all its wake-up needs.

`WatchStreams`, `WatchUsers`, and `WatchImports` open without `UpdateLookup`, so an update written with `$set` carries no document and sends no browser nudge; only whole-document saves do. `WatchDomain` does use `UpdateLookup`, because the upgrade runner writes `databaseVersion` with `$set` and never touches the cached record, so the watcher is the only thing that brings the cache up to date. A stale cached version is harmless on its own, because every whole-document save starts from a `Domain.Load` of the stored record rather than from the cache (see [../service/AGENTS.md](../service/AGENTS.md)), but `UpgradeMongoDB` reads its starting version from the cache at boot, and a version that never arrived would re-run migrations after the next restart (see [BOOT-MIGRATIONS](../../emissary-specs/projects/BOOT-MIGRATIONS.md) §2).

## The Domain record's `_id` is the zero ObjectID

The Domain is a singleton stored with `_id: ObjectId("000000000000000000000000")`: nothing assigns `DomainID`, and `UpgradeMongoDB` filters on `primitive.NilObjectID`. The "skip zero IDs" guard in the realtime watchers must never be copied into `WatchDomain`, which would then publish nothing at all.

## Upgrade slots are append-only, and every new migration must be idempotent

[../AGENTS.md](../AGENTS.md) states the never-reuse-a-slot rule; the local mechanics live in [upgrade.go](upgrade.go), where the slice index IS the stored `databaseVersion` (slot 0 is nil). Retired migrations become no-op stubs in place (v001–v019), never deleted or renumbered. Because slot numbers were reused on dev branches in the past, version tracking is an optimization, not the safety mechanism: write every migration idempotent — plan-then-write, delete only true duplicates, backfill only nulls — so a later slot can safely re-run it on a database whose version number lies. `reconcileRules` (written for v027, re-run by v028) is the pattern.

## Uncommitted is not unrun

A slot runs the first time any server boots with it, and a dev server started from a worktree boots with whatever is on disk. Slot 37 was changed in place on 2026-10-11 because it was uncommitted, but the local dev databases had already run the first version at boot and recorded version 37, so they kept its `Person` values and the corrected slot never reached them; slot 38 had to repair both versions. Once a slot exists on disk, treat it as run: correct it in the next slot. Folding the correction back is possible only before release, and only by also resetting `databaseVersion` on every local database that ran the later slot, as was done when slot 38 was merged into 37.

## A new unique index must ship with the reconcile that clears its violations

`indexer.Sync` builds indexes at boot; a unique index over legacy data E11000s on every start and never builds, with no path to recovery except code. Either clean the data in a new upgrade slot before the index first ships (v027/v028), or dedupe inside the sync function itself immediately before `indexer.Sync` (`deduplicateResponses`, `deduplicateFollowing` in [sync](sync/)) with the dedupe failure reported, not fatal, so the query indexes still build.

A failed build also costs the index it replaced. `indexer.Sync` drops a changed or renamed index before it creates the new one, and only reports a failed create, so until the dedupe succeeds the collection has no index on those keys at all, and every lookup on them scans the collection without an error.

`idx_Stream_Token` is the deliberate exception: it became unique with no reconcile (Ben, 2026-11-03). A Domain where two live Streams share a token, or more than one has none, builds no token index at all until those Streams are fixed by hand.

## `parentId` never means "owner", and on Follower it is shared across types

Follower's `parentId` holds a User, Stream, OR Search ID depending on `type`, so a filter on `parentId` alone is correct only by the accident that ObjectIDs don't collide — always AND a `type` clause ([followers.go](followers.go)). CollectionItem's `parentId` holds the parent object's ID (the Stream for Likes/Replies), not the owning User's: a count or delete filter fed a UserID matches zero rows, and the failure is silent — counters refresh to 0, deletes orphan rows. Before writing any hand-built bson/exp filter that touches `userId` or `parentId`, check which identity the field actually stores on that model.

## Everything here bypasses the service layer — keep business writes out

This package exists for Mongo-only features (aggregation pipelines, raw multi-document updates, index sync, migrations) that the `data` package cannot express. Its writes skip model schema validation, service side effects, and postcommit task publication, so it is for denormalized counters, reconciliation, and migrations — not CRUD, which belongs in service. `mongoCollection` ([utils.go](utils.go)) unwraps only data-mongo collections and returns nil for anything else; per [queries.go](queries.go), this package is the seam to rewrite if the database ever changes.

## v027 keys ACTOR rules by the RAW trigger — both MatchKey shapes live on disk

Service `Rule.Save` keys ACTOR rules by the resolved canonical actor URL, but [upgrades/v027.go](upgrades/v027.go) computes `model.RuleMatchKey(record.Type, record.Trigger)` from the raw stored trigger, because a migration cannot resolve handles over the network per-row. Both shapes persist, and point lookups probe both (`loadActorRule` in [../service/rule_blocks.go](../service/rule_blocks.go)). Do not write a migration that "fixes" raw-keyed rules by resolving them — that re-introduces network calls into a migration — and see [../model/AGENTS.md](../model/AGENTS.md) for the matching-engine side of this contract.

## A NotificationLog is one document per User, and that is what orders it

[notificationLog.go](notificationLog.go) keeps each User's counter and newest 200 entries in a single document. An append is ONE atomic update: a two-stage update pipeline that increments `seq` and pushes the entry numbered with the new value, then slices to the newest 200. A counter in one document and entries in another would let a reader see entry 6 before a slower writer stored entry 5, and skip 5 for good; in one document a reader sees 1..N or nothing new. `TestNotificationLog_ConcurrentAppendsHaveNoGapsOrDuplicates` races sixteen writers on the local replica set.

**It used to be a read-then-compare-and-set with eight retries, and that lost entries.** On a real replica set, eight concurrent writers exhausted the retries and the losing append was dropped (2026-11-30). Do not go back to an optimistic retry loop for a hot per-User document.

**The pipeline is safe from the broadcasting `$set` below** because `seq` is a scalar and `entries` is rebuilt with `$concatArrays`, which treats the stored array as one array. Every value from Go goes through `$literal`, so a string beginning with `$` is stored as text, not read as a field path (`TestNotificationLog_StoresDollarStringsLiterally`).

**An entry means "the unread dot may have changed", not only "a notification surfaced".** `service.Notification.appendNotificationLog` is the one publisher. A notification that surfaces names itself (`notificationId`, `type`). A bulk change (`MarkRead`, `MarkAllRead`, `Delete`, `DeleteMany`, and the `DeleteBy*` family) passes a zero ID and an empty type, so the entry carries no `notificationId` and the stream sends none. The reader never trusts an entry's content anyway; it asks `/@me/notifications/badge`. Reads announce only when `queries.RawUpdateCount` reports a changed row, and removals only when an UNREAD row went, once per call and once per User (`notificationChanges`). Removing a read row, or marking read what was already read, announces nothing. Two paths are left out on purpose. `PurgeOverCap` trims READ rows first and, when it must trim UNREAD ones, keeps `capacity` unread rows, so the dot cannot change. `PurgeBefore` is a daily hard delete by age with no per-User handle, and the dot is also rendered server-side on each page load. A template that sets a Notification's state through `with-notification` and a save step would change read state without announcing; no shipped template does.

**Readers get a page, never the whole log.** `LoadNotificationLogAfter` filters and slices the entries in a find projection (aggregation expressions there need MongoDB 4.4+), and computes the oldest retained sequence as `earliest`. Every open stream re-reads on each wake-up and every 10 seconds, so loading all 200 entries each time is what this avoids.

**Without a replica set, the log still works but wakes slowly.** `WatchNotificationLog` needs a change stream; on a standalone MongoDB the watcher logs one warning and stops, and readers see new entries only on the stream's 10-second re-read.

## An AccessLog is a NotificationLog for an Identity, and shares its one write

[accessLog.go](accessLog.go) keeps each Identity's counter and newest 20 entries in one document, and appends through the same `appendLog` and `logPageProjection` as the NotificationLog. Change the shared helpers once, for both. An entry means only "what this Identity may read changed": it carries a number and a date, never a Circle or Product, so `/@guest/streams/access` reveals nothing a reload would not.

- **Every path that recalculates an Identity's access appends.** `Identity.RefreshPrivileges` (which `Privilege.Save` and `Privilege.Delete` call) and `Identity.Save` (where `uniquify` can move another Identity's purchases onto this one) both append only when the set of Circles and Products changed (`samePrivileges`). `Identity.Save` also saves that recalculated list again: until 2026-12-01 it recalculated after saving and kept the result only in memory, so a merged purchase was never stored. `TestIdentity_RefreshPrivileges_AppendsAccessLogOnlyOnChange` and `TestIdentity_Save_MergedPrivilegesAreStoredAndAnnounced` hold them.
- **It is published post-commit and inline,** like the NotificationLog. A page that reloads on the entry finds the Privilege already saved.
- **`Privilege.DeleteByCircle` does not refresh the Identity,** so deleting a Circle sends no entry. It also leaves `Identity.PrivilegeIDs` stale until the next refresh. That is older than the AccessLog, and still open.
- **`WatchAccessLog` wakes readers on every server** through `realtime.TopicAccessLog` (14), addressed by the Identity.
- **`Identity.Delete` and `SaveOrDelete` remove the log outright,** because it holds nothing worth recycling.

## A ConversationLog is a content-free log for a User's direct messages

[conversationLog.go](conversationLog.go) is the AccessLog's shape again, keyed by the User and kept at 20 entries, behind `/@me/streams/conversations`. An entry means only "this User's direct messages changed": a number and a date, never a thread, sender or text. It shares `appendLog`, `logPageProjection` and, in the handler, `contentFreeLogBatch` with the AccessLog.

- **One helper appends, from the service that changes the rows.** `service.appendConversationLog` (post-commit, inline) is called when a NEW DIRECT notification is saved (whether or not it surfaces, because a User who turned DIRECT notifications off still has a conversation list), when a direct message is sent or edited (`Object.publishDirectMessageSent`, Notes only, not polls), and from the `Notification` service wherever DIRECT rows are read or removed: `MarkRead`, `MarkAllRead` (when its types are empty or include DIRECT), `Delete`, and the bulk deletes (`DeleteByUserID`, `DeleteByObjectURL`, which announce once). So the web view, the notifications tab, the Mastodon API and the rule cleanup all reach it. The NotificationLog cannot stand in: it follows the unread dot, not the conversation list.
- **`loadLogAfter`, `deleteLog` and `watchLog` are shared** with the AccessLog; a new content-free log passes its collection name and message constructor.
- **Not announced:** a refresh of a DIRECT notification that already exists (an edit from the sender does not reach the log), and deletion of a User's whole account, which deletes the log instead (`User.deleteStreamLogs`).
- **`WatchConversationLog` wakes readers on every server** through `realtime.TopicConversationLog` (15), addressed by the User.

## A PrivilegePeriod outlives its Privilege, and is never recycled

[privilegePeriod.go](privilegePeriod.go) records when each **purchased** Privilege was active, so a former subscriber keeps what was published while they were paying ("yours to keep"). Privileges are soft-deleted when a subscription lapses and `RecycleDomain` purges them 30 days later, so the history lives in its own `PrivilegePeriod` collection, which is deliberately **not** in `service.Factory.Collections()`. Adding it there would let the nightly recycle erase every reader's kept access a month after they cancel.

- **One open period per Privilege.** `service.Privilege.Save` opens (or refreshes) it with an upsert, and a unique partial index on `privilegeId` where `endDate == 0` makes two servers saving at once produce one period; the loser's duplicate-key error retries as an update. `TestPrivilegePeriod_ConcurrentOpensMakeOnePeriod` races sixteen writers. `service.Privilege.Delete` closes it at the Privilege's `deleteDate`; resubscribing opens a new one.
- **Grants only grow.** An open period `$addToSet`s the Privilege's Circle and Product IDs, so removing a Circle from a purchase (`DeleteByCircle`) never takes back what was already kept.
- **Only purchases record periods** (`RemotePurchaseID != ""`). A Circle membership granted by hand keeps nothing once removed.
- **Dates are milliseconds, `Stream.PublishDate` is seconds.** `PrivilegePeriod.Covers` (one Stream, used by `Permission.hasPrivilege`) and `Permission.KeptCriteria` (lists, used by `build.Common.defaultAllowed`) round the same way: start inclusive, end exclusive. `TestKeptAccess_ListsAndSingleChecksAgree` holds the two together on a real database; change both or neither.
- **Version38 backfilled existing purchases.** Lapsed purchases already recycled before it ran cannot be recovered.
- **Not yet covered: the Mastodon API.** Its calls carry no guest Identity (`service/stream_mastodon.go`), so neither current nor kept paid access reaches it; it serves only what is shared with the caller's groups.

## Nothing purges SearchResults by age

There is no global time-based purge. The daily tasks are PurgeActivityStreamCache, PurgeErrors, PurgeDomeLog, Shuffle, RecycleDomain, PurgeImports, and PurgeNotifications; hourly is PollFollowing-Index; startup queues only the Stripe Connect repair ([BUG-179](../../emissary-specs/bugs/_done/BUG-179-Stripe-Connect-Webhook-Secret-Never-Stored.md)), which purges nothing. `queries.Recycle` only touches rows with `deleteDate > 0` older than 30 days, and SearchResults are **hard** deleted, so they never carry a deleteDate — and there is no TTL index on the collection. A SearchResult therefore lives forever unless something deletes it explicitly. Do not assume a retention window exists when reasoning about growth or about stale rows.

## An aggregation-pipeline `$set` BROADCASTS across an existing array

An update pipeline whose new value references the field it is replacing (`{$set: {loc: {type: "Point", coordinates: "$loc"}}}`) does **not** replace an array-valued field. It produces an array of N identical documents, one per original element. Only a real MongoDB shows this — reasoning about it does not. Use a plain, non-pipeline `$set` with a literal document computed in Go.

Related and still open: `idx_SearchResult_Notified` indexes `notifiedDate`, which nothing writes, so the compound index is unusable for the lock query (its leading field is always missing). It looks copied from the SearchQuery index set where the field is real. By contrast `lockId` and `timeoutDate` ARE real despite being absent from `model.SearchResult` — `queries.LockSearchResults` writes them, bypassing the model on purpose. All three are recorded in the allow-list in `sync/searchResult_test.go`.

## A Stream's rank starts at 1, and 0 means "not set"

`build.StepSort` numbers children from 1, and `Stream.Save` gives any Stream ranked 0 the rank `MaxRank` returns, which is one after its highest-ranked sibling. `MaxRank` returns 1 for a parent with no children; it used to return 0, so the first song of every album was ranked "not set", federated as track 0, and moved after its siblings the next time it was saved. Bandwagon publishes `rank` as a song's `position` and ID3 track number, so keep ranks counting from 1 (`TestMaxRank`).

## Tag NewsItems are cleaned up by two statements, and two new collections ship their own unique indexes

[tagFollow.go](tagFollow.go) holds the bulk writes that followed hashtags need: `NewsFeedRemoveMatchedTag` (unfollow: soft-delete what only that tag brought and the User never responded to, then `$pull` the tag from everything else) and `NewsFeedPurgeIndirectItems` (the sweep's retention purge), served by `idx_NewsFeed_User_MatchedTags` and the partial `idx_NewsFeed_Tag_CreateDate`. Both bypass `NewsFeed.Save` on purpose: one tag can bring thousands of items, `Save` sleeps a millisecond per item, and tag items belong to no Folder, so no unread count changes. They run on the session's context, so they join the request's transaction. `TagFollow` (`idx_TagFollow_User_Value`) and `RelaySubscription` (`idx_RelaySubscription_Relay_Kind_Value`) are new collections, so their unique indexes needed no reconcile. `RelaySubscription-Sweep` is a further hourly task (every four hours), beside `PollFollowing-Index`.

[tagBackfill.go](tagBackfill.go) is the `TagBackfill` ledger that bounds backfills (see [../service/AGENTS.md](../service/AGENTS.md)): one row per `(userId, value)` stamped with the Unix second it last ran, claimed by one upsert whose filter matches only a row older than a day, so the unique `idx_TagBackfill_User_Value` refuses a second claim within the day as a duplicate key, which `TagBackfillClaim` answers FALSE. It has no model type and no `deleteDate`: the sweep hard-deletes rows older than a day. It is a new collection, so its unique index needed no reconcile. `TestTagBackfillClaim_ConcurrentClaimsWinOnce` races sixteen claims.

## FEP-7aa9 writes are one upsert or one conditional update each

[featureAuthorization.go](featureAuthorization.go) mints a User's stamp for a collection and requester with one `FindOneAndUpdate` upsert behind the unique partial `idx_FeatureAuthorization_User_Collection_Requester` (it replaced the narrower `idx_FeatureAuthorization_User_Collection`; every row satisfies the wider keys, so no reconcile), reporting whether it inserted by comparing the returned `_id` with the one it minted and reading the winner's row (not inserted) after a duplicate key, and revokes it with one conditional soft delete that reports whether it was the call that did it. The Recommends consent writes at the end of [recommendation.go](recommendation.go) each match the request id or the authorization URL AND the account the row names, so an answer signed by anyone else matches nothing, and a late or repeated answer changes nothing. `UserSetProfileFingerprint` ([user.go](user.go)) writes a fingerprint only over the one the caller read, so one server federates the Update. The two new `Recommendation` indexes are partial on a non-empty value, so older rows add nothing to them.

## A suggestion dismissal is one upsert, and its unique index is not partial

`UpsertSuggestionDismissal` ([suggestionDismissal.go](suggestionDismissal.go)) writes with `$setOnInsert`, so a second dismissal keeps the first date, and `idx_SuggestionDismissal_User_Actor` (unique on `userId, actorId`) turns two servers' simultaneous inserts into one row and a duplicate-key error, which the query reads as "already recorded". Rows carry no `deleteDate` and are never soft-deleted, so the index has no partial filter and the service reads the collection without `notDeleted`. It is a new collection, so the index needed no reconcile.

## A RemotePack is one upsert per page, guarded by its read date

`UpsertRemotePack` ([remotePack.go](remotePack.go)) follows `UpsertRemoteProfile`: it matches the unique `sourceUrl` (`idx_RemotePack_Source`) AND `fetchedDate <= this read`, so a late, older read never overwrites a newer one, and a duplicate-key error (another server created the row at the same moment, or the stored copy is newer) is retried once as an update, which then applies or matches nothing. `sourceUrl` and `deleteDate` reach an inserted row from the filter. `PurgeRemotePacks` hard-deletes a source's packs not listed for 30 days. `TestUpsertRemotePack_ConcurrentReadsMakeOnePack` races sixteen writers.

## A remote profile read is claimed before it is queued

`ClaimRemoteProfileQueue` ([remoteProfileQueued.go](remoteProfileQueued.go)) upserts `{actorId, queuedDate: {$lt: cutoff}}`, so it updates only a row older than the window, and inserts when there is none. Under `idx_RemoteProfileQueued_Actor` (unique on `actorId`), every racing writer but one either misses the filter and has its insert refused, or is refused outright, and reads the duplicate-key error as "someone else claimed it". `actorId` reaches an inserted row from the filter's equality; never repeat it in `$setOnInsert`.

## A tag unfollow must not delete what a saved Collection also brought

`NewsFeedRemoveMatchedTag` soft-deletes an item only when its origin is TAG or COLLECTION (neither is a Following), its only matched tag is the one unfollowed, the User never responded, AND `collectionIds` is absent or empty (`noCollections`: a `$pull` can leave `[]`, so both shapes count). An item a Collection also brought keeps its place and only loses the tag. `idx_NewsFeed_User_CollectionIDs` is the Collection counterpart of `idx_NewsFeed_User_MatchedTags`. `CollectionMember` (`idx_CollectionMember_Actor` unique, `idx_CollectionMember_NextFetch`) is a new collection, so its unique index needed no reconcile; rows are fetch bookkeeping and are hard-deleted. The retention purge (`NewsFeedPurgeIndirectItems`) still looks only at origin TAG.

## `CollectionMember` rows are claimed, written and finished by conditional updates

[collectionMember.go](collectionMember.go) is every write to the saved Collection reader's fetch state. `CollectionMemberClaim` sets `leaseUntil` only on a row that is not GONE, is due, and has no live lease, so of several servers exactly one wins. `CollectionMemberTake` is the Member task's own start: it sets a fresh lease on a row that is not GONE and is due, whatever lease the row holds, because Index leased it to queue that task. `CollectionMemberFinish` writes the outcome and unsets the lease only while `leaseUntil` still equals the caller's, so a task that lost its lease writes nothing. `CollectionMemberEnsure` is one upsert, and the unique `actorId` index turns a lost race into a no-op. The reads name ids in chunks of 1000 so a large demand never builds one huge filter. Never write the row with a whole-document save: a slow task would overwrite a newer holder's lease.
