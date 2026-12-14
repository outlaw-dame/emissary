# realtime — Notes for AI Agents

See [README.md](README.md) for what this package is. The `Broker` tracks connected SSE clients and fans realtime messages out to them; the HTTP side lives in [../handler/sse.go](../handler/sse.go) and the routes in [../server.go](../server.go).

## Messages are droppable nudges, never payloads

A `Message` means "something changed, refetch" — the browser responds by re-requesting the page fragment. Delivery in `notifySSE` ([broker.go](broker.go)) is a non-blocking send into each client's 16-slot buffer; a full buffer silently drops the nudge and the next event (or a page load) brings the client current. Do not build anything on these messages that cannot tolerate a drop, and do not make delivery blocking — the non-blocking send is what keeps one wedged client from stalling everyone.

## Clients are keyed by object ID and topic, and `Client.StreamID` is not always a Stream

The broker's `objects` map is keyed by whatever ObjectID the client watches — a Stream's, a User's, or an Import's — despite the field name. `TopicAll` (0) subscribes to every topic for that object; otherwise the client's topic must equal the message's. Topic constants in [constants.go](constants.go) are deliberately non-sequential (`TopicFollowingUpdated` is 8) and travel as integers inside stored `PublishRealtimeMessage` task args, so never renumber an existing one.

## Broker delivery has two live entry paths — new publishers use the post-commit task

`Broker.Send()` delivers synchronously and is the target of the `PublishRealtimeMessage` inline task (see [../consumer/publishRealtimeMessage.go](../consumer/publishRealtimeMessage.go)), which services publish via `postcommit.Publish(..., queue.WithInline())` so the nudge fires only after the transaction commits. The `updateChannel` path (fed by `factory.SSEUpdateChannel()` from several service files and the `queries.Watch*` change streams) still exists but sends mid-transaction — a browser nudged that way can refetch before the commit lands and render stale data. Convert channel sends to the post-commit task when touching them; do not add new ones.

## Never close a client's `WriteChannel` from the broker

`notifySSE` runs on its own goroutine per message and may hold a just-removed client in its delivery snapshot; closing the channel from the `RemoveClient` arm would panic with "send on closed channel". The handler's read loop exits on its request context and the channel is garbage-collected. The `RULE` comment in [broker.go](broker.go) marks this; leave the pattern alone.

## Snapshot under the read lock, send outside it

`notifySSE` copies the matching clients under `mutex.RLock`, releases the lock, then sends. Holding the lock across sends would serialize delivery against every connect/disconnect. Likewise the `TopicNewReplies` 2-second settle delay is a deliberate hack that must stay off the `listen()` goroutine — `listen()` hands each message to `go b.notifySSE(...)` precisely so that delay (and slow clients) cannot block connect/disconnect handling.

## `Message.Event` conventions differ by topic

Stream-ish topics (`Updated`, `ChildUpdated`, `NewReplies`, `FollowingUpdated`, `ImportProgress`) set `Event` to the object's hex ID, and templates subscribe with `hx-trigger="sse:{{.ID.Hex}}"`. The inbox and notification topics leave `Event` empty, producing the default `message` event that templates catch with `hx-trigger="sse:message"`. [message.go](message.go) constructors encode this; changing an event name breaks templates silently.

## The `/@:userId/sse` route is a deliberate compat alias with no ownership check

Authenticated SSE lives at `/@me/sse...`; the extra `/@:userId/sse` route in [../server.go](../server.go) exists because pages rendered from stale templates still name the User in the URL and would otherwise fall through to `/@:userId/:action`, logging an error on every reconnect, forever. The handler (`ServerSentEvent_Me`) never reads the URL param — it streams the signed-in User from the auth cookie — so the alias cannot leak another user's events. Do NOT add a 404-on-mismatch guard: that 404 is itself a logged error and regenerates the exact flood the alias exists to stop (realistic trigger: switching accounts with an old tab open). Remove the alias only once stale pages and third-party skins have aged out.

## Broken SSE clients reconnect forever — two amplifiers to remember

Git-backed template folders are pinned at process start (`Filesystem.Watch` only supports the FILE adapter), so a template fix that changes an SSE URL needs a server restart before production stops serving the old markup. And the vendored htmx SSE extension's reconnect backoff is locally PATCHED (`Math.pow(2, retryCount)` — upstream's `2 ^ retryCount` is XOR and never backs off) in both copies under [../_embed/templates/theme-global/resources/](../_embed/templates/theme-global/resources/) (`htmx/ext/sse.js` and `htmx-1.9.12/ext/sse.js`); re-apply the patch when upgrading htmx.

## The broker is per-process state

Each domain factory owns one `Broker`, and it only knows about sockets attached to this process. Anything that must reach clients on another node cannot go through this package as it stands — which is also why the `PublishRealtimeMessage` task runs inline instead of through queue storage.

**The durable conversation stream rides the same way.** `/@me/streams/conversations` ([../handler/stream_conversations.go](../handler/stream_conversations.go)) reads the User's content-free `ConversationLog`, and `queries.WatchConversationLog` sends `TopicConversationLog` (15, event `conversation-log`) to wake it.

**The durable notification stream is the exception, because it does not ride the broker's messages.** `/@me/streams/notifications` ([../handler/stream_notifications.go](../handler/stream_notifications.go)) reads each User's `NotificationLog` from MongoDB, so a reader on any server sees an entry written on any other, and a reader that missed entries asks for them by offset. The broker only wakes its readers: every server's `queries.WatchNotificationLog` sends `TopicNotificationLog` (13) when any server appends, and a lost wake-up costs at most the stream's 10-second re-read. Its `Event` is `notification-log`, never empty, because `/@me/sse` subscribes with `TopicAll` and an empty event would fire every `sse:message` trigger on that connection.

## Attach and detach through `Subscribe` and `Unsubscribe`, never the raw channels

`AddClient` and `RemoveClient` are unbuffered, so a send on either blocks forever once the broker's loop has stopped (`Close`), which leaks the calling goroutine. `Broker.Subscribe(ctx, client)` gives up and returns false when the broker is closed or `ctx` ends, and `Broker.Unsubscribe(client)` gives up when the broker is closed. `Broker.Done()` is closed on shutdown, so long-lived readers select on it and end with the broker. `handler/sse.go`, `brokerWaker` and the Mastodon streaming socket all use these. `Close` is safe to call twice.

## Live Durable Stream reads are capped per User, per server

`handler/stream_limit.go` lets one User (or Identity, for the access stream) hold at most 20 long-poll or SSE reads of one stream open at once on one server, and answers 429 with `Retry-After` past that. Catch-up reads and HEAD take no place. The count is in memory, so the cap is per server, like the broker.

## Browser SSE routes are capped, time-limited and kept alive

Every route in `handler/sse.go` goes through `serveEventStream`, which holds one place under a `liveStreams` limiter for as long as the connection lives and gives it back from one deferred call, however the connection ends.

- **Who is counted.** A signed-in User is counted by the User ID in their authorization, across all of `/@me/sse...`, the `/@:userId/sse` alias and import-progress: 64 at once, and 10,000 across all Users of one Domain. Anyone else is counted by the address `factory.ClientIP` resolves: one IPv4 address, or one IPv6 `/64` block (IPv4-mapped addresses count as IPv4): 20 at once per address, and 2,000 across all visitors of one Domain. The visitor ceiling is deliberately lower than the user one so anonymous traffic cannot crowd out signed-in Users. The key is never read from the URL. Public and private Stream routes pick the limiter from the visitor's authorization, with no database lookup.
- **Limits are per Domain, with one process-wide total.** Each Domain has its own broker and its own counts (keyed by the hostname in the Domain's configuration, never by the request), so one Domain cannot use up another's places. One Domain can hold at most 12,000 connections. Every Domain also counts against `maxSSEProcess` (20,000, in [../handler/sse.go](../handler/sse.go)), so several Domains together cannot pass the process's file descriptor limit. 20,000 assumes a limit of 65,536 descriptors; on a host with a lower limit, raise `ulimit -n`. The counts are in memory, so everything here is per process, like the broker.
- **Behind a reverse proxy, set `clientIpStrategy`.** The default strategy, `REMOTE-ADDR`, uses the connecting address. Behind a proxy that is the proxy's own address, which is a valid IP, so every anonymous visitor to that Domain lands in one bucket of 20 and the rest are refused with 429. Nothing fails loudly. Configure `SINGLE-IP-HEADER` (with `clientIpHeader`) or `RIGHTMOST-TRUSTED-COUNT` (with `clientIpTrustedCount`) to match the proxy. The server never trusts `X-Forwarded-For` or `Forwarded` on its own, because a client can set them; when the strategy is `REMOTE-ADDR` and a request still carries one, the log warns (at most once a minute) that the strategy may be misconfigured.
- **Shared addresses share the allowance.** Because IPv6 visitors are grouped by `/64`, everyone in one `/64` shares the 20 connections: a home or office network that hands out addresses by SLAAC with no NAT66, and some carrier or relay ranges. IPv4 behind NAT behaves the same way. This is accepted, because counting each IPv6 address alone would give a client a fresh allowance for every address it could use.
- **Unidentified visitors.** An anonymous visitor whose address cannot be resolved (a Unix socket listener, or a header strategy whose header is missing) gets a `403` with `Cache-Control: no-store`, is not counted, and does not reach Digital Dome. The log notes it at most once a minute.
- **Refusal.** Over a cap the server answers `429` with `Retry-After: 15` and `Cache-Control: no-store`, before any stream headers. The htmx SSE extension sees the closed `EventSource` and reconnects with its own exponential backoff. HEAD returns the stream headers and takes no place.
- **Lifetime.** A connection ends after 4 hours plus up to 30 minutes of jitter taken from a hash of the client's random ID, so a fleet restart does not bring every browser back in the same second. The response simply ends, and the browser's `EventSource` reconnects by itself (the htmx extension does nothing in that state). There is no `Last-Event-ID` replay on purpose: messages are droppable nudges, and a page load or the next nudge brings the client current. The Durable Streams are the resumable ones.
- **Heartbeat and write deadline.** A `: keepalive` comment goes out every 25 seconds, and every write sets a 10 second write deadline first (`http.ResponseController`). A peer that stops reading hits the deadline and is dropped. The broker is never held up by it, because delivery into the 16-slot buffer is non-blocking.
- **Shutdown.** The loop also selects on `Broker.Done()`, so open connections end when the server closes the broker.

The durations live in `sseTiming` so tests can shorten them. The counts are in memory, so every cap is per process, like the broker.
