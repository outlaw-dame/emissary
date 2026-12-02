# Mastodon API handlers

Emissary's implementation of the Mastodon-compatible client API, wired into `echo` through `benpate/toot` (the API surface) and `benpate/toot-echo` (route registration and Bearer-scope enforcement). Each handler is a closure over `*server.Factory`.

## Authorization is per-handler, not automatic

**`toot-echo` only enforces the OAuth *scope* (e.g. `read:statuses`); it does NOT check whether the caller may touch the specific object.** Any valid token clears the scope gate, so every handler that loads a user-owned object must authorize the object itself. Skipping this is an IDOR — it was the original bug in `GetStatus_Source` and `PostStatus_Translate`. When adding a handler that loads a stream or message by ID or URL, add the authorization check before returning or mutating anything.

## Reads use `userCanStream`; writes use `userOwnsStream`. Do not mix them.

The two gates answer different questions and are deliberately separate ([utils.go](utils.go)):

- **Reads** (`view`, source, translate) → `userCanStream(..., "view")`, which runs the template's `UserCan` visibility policy. A published post is world-readable; a restricted one follows its template/state access list. Author-only would wrongly hide public posts.
- **Writes** (edit, delete) → `userOwnsStream`, which is author-only (`stream.IsAuthor`) plus a `DomainOwner` escape hatch for moderation. This matches the Mastodon model (a status belongs to one account) and, critically, **ignores the template's access list** — routing writes through `UserCan("edit"/"delete")` could grant a non-author write access if a template shares that role with a group.

## Never use `stream.IsMyself` as an author check.

**`model.Stream.IsMyself` ALWAYS returns `false`** — it means "is this object the user's own profile," which a Stream never is. Using it as an "am I the author?" gate rejects the real author too (this silently broke `PutStatus` and `DeleteStatus`). The author predicate is `stream.IsAuthor(userID)`, which also guards against a zero `authorID` matching a zero-author stream. See [status_authorization_test.go](status_authorization_test.go).

## List endpoints must filter visibility inside the query, not per-object.

A list handler can't call `userCanStream` on results it already fetched — by then the leak is the query itself. `Stream.QueryByUser` ([service/stream_mastodon.go](../../service/stream_mastodon.go)) is the choke point for Mastodon list reads: it takes the caller's `Authorization` and ANDs in `visibilityCriteria` (owner/domain-owner see all; everyone else gets `publishDate < now < unpublishDate` plus `defaultAllow ∈ caller's permissions`, failing closed). Any new list query must either go through it or apply the same predicate — filtering on `ownerId` alone is the IDOR that hit `GetAccount_Statuses`.

## `getStreamFromURL` resolves the domain from the *stream URL's* host — known gap.

[utils.go](utils.go) parses the caller-supplied URL and calls `ByHostname(parsedURL.Host)`, so the factory and permission service can belong to a different domain than the request. The per-handler authorization now gates content, so this is not an open confidentiality hole, but two things remain to revisit when returning to this API: a caller can still trigger a lookup against an arbitrary domain on the server, and `GetStatus` evaluates `UserCan` with a foreign domain's permission service against the caller's home-domain `Authorization` (the UserID is meaningless in that domain).

Used by `GetStatus`'s own URL-permalink fallback and by `PostStatus_Translate`, both of which still take the gap above. `DeleteStatus`, `GetStatus_Source`, and `PutStatus` instead resolve the request's own domain from `t.Host` and load the Stream via `loadStreamByStatusID` (a hex status ID, falling back to a URL) -- `DeleteStatus` used to call `getStreamFromURL` directly, which parses the *status ID* as a URL to find the domain; a bare hex ID has no host, so every delete failed with 421 regardless of who owned the post. `PostStatus_Translate` has the identical latent bug (an ID-shaped `t.ID` fails the same way) and has not been fixed.

## Every implemented handler must use one of three authorization shapes

A full cross-handler pass confirmed the package holds to this; keep it that way when implementing stubs:

1. **Caller-scoped queries/loads** — the service call takes `auth.UserID` (or `auth.ClientID`) as a filter: followings, rules (blocks/mutes), folders/lists, news feed, responses, markers, profile edits.
2. **Stream gates** — `userCanStream` for reads, `userOwnsStream` for writes, per the sections above.
3. **Query-level visibility criteria** — list queries like `Stream.QueryByUser`, per the section above.

Creates must pin ownership from the token (`folder.UserID = auth.UserID`, `rule.UserID = auth.UserID`, `following.UserID = auth.UserID`) — never from a transaction field.

## Every Mastodon-created post is world-readable — `PostStatus` ignores `visibility`.

`PostStatus` hard-codes the `outbox-message` template, whose `view` action is `anonymous` in **every** state, and silently discards `txn.PostStatus.Visibility` (`public | unlisted | private | direct`). A client posting a followers-only or direct status gets a public post. Until visibility is mapped to restricted templates/roles, reject non-`public` visibility values instead of silently publishing.

Template `view` audit (2026-07-04): the restriction machinery itself is sound. `calcDefaultAllow` and `UserCan` both read the same state-aware `AccessList` (`roles` + `stateRoles[state]`, anonymous short-circuits), recomputed on every save. `stream-article-base` restricts unpublished articles to `author`/`editor` and opens `viewer` only when `published`; `stream-photograph`/`stream-collection` never grant `anonymous` unless shared. The gap is only that Mastodon posts never use any of it.

## Open follow-ups (not yet done)

- **`PostStatus` visibility mapping** (or explicit rejection), per the section above.
- **`UserCan` has no publish-window check.** By-ID reads (`GetStatus`, source, translate) of an anonymous-`view` stream pass even when the stream is unpublished or expired; only list queries filter `publishDate`/`unpublishDate`. Low exposure today (the create flows publish immediately), but add the window to `userCanStream` for non-owners for defense in depth.
- **`getStreamFromURL` hostname trust**, per the section above.
- **`GetAccount` ignores `user.IsPublic`.** Any token can resolve any local profile URL to public-field data (`User.Toot()` exposes no email). This matches Mastodon semantics, but revisit if Emissary ever promises non-discoverable profiles.
- **`PostStatus` ignores `ScheduledAt` semantics.** It sets `PublishDate` from the field, then publishes immediately anyway. Feature gap, not a security issue.

## Followed hashtags

`POST /api/v1/tags/:name/follow` and `/unfollow` ([tags.go](tags.go)) and `GET /api/v1/followed_tags` ([followed_tags.go](followed_tags.go)) are caller-scoped (shape 1) over `service.TagFollow`: the User is always `auth.UserID`. Follow and unfollow are idempotent, accept a tag this server has never seen, and answer 404 for a name that is not a hashtag (Mastodon's answer), 403 for one the domain owner blocked, and 422 for a new tag past `service.TagFollowMaxPerUser` (100). Unfollow answers with the tag as Follow names it (its stored spelling), never the raw path segment. `followed_tags` defaults to 100 and caps at 200, as Mastodon does, newest first, paged by the follow's creation time. `GetTag` fills `following`. Mastodon has no call that follows several tags at once, so a client follows an onboarding list one tag at a time; the htmx `follow-tags` step takes a list.

## FEATURE notifications stay out of the API

`FEATURE` (an account on another server added the User to a FEP-7aa9 Collection) is excluded from `GET /api/v1/notifications` with `DISLIKE` and `RECOMMEND`. Mastodon's nearest type, `added_to_collection`, carries a Collection entity this handler cannot build from a remote FeaturedCollection without fetching it, and a half-filled entity would break clients that read it.

## Follow suggestions name only true reasons, and never a value Mastodon does not define

`GET /api/v2/suggestions` and the deprecated `GET /api/v1/suggestions` ([suggestions.go](suggestions.go)) are served outside toot, because toot's `object.Suggestion` has only `source`. The toot API leaves `GetSuggestions` nil, so toot-echo registers no v2 route, and `server.go` registers ours after toot-echo anyway, because Echo keeps the last handler registered for a method and path (`TestEcho_LastRegistrationWins`, `TestRoutes_SuggestionsAnswerHere`). `DELETE /api/v1/suggestions/:account_id` is served here too, because toot scopes it as `read`, and Mastodon requires `write` or `write:accounts`.

- **Authorization is the toot routes' own, and never weaker.** `authorizeSuggestions` refuses a request with no Bearer token before reading anything, then runs the same `Authorizer` (signature, expiry, a live OAuth grant), then requires `read` or `read:accounts` for the list and `write` or `write:accounts` for a dismissal, as Mastodon does (403 otherwise), and a User (an application token alone is refused with 422, as `require_user!` does). Those three refusals are answered directly as `{"error": ...}` and never reported, because a client with the wrong token is not a defect; a failure inside the Authorizer is still returned and reported. The list is caller-scoped (shape 1): `service.Suggestion.Query` takes the token's User.
- **`sources` holds only Mastodon's five values** (`featured`, `most_followed`, `most_interactions`, `similar_to_recently_followed`, `friends_of_friends`). Tusky and other clients decode it as an enum, so one unknown value can fail the whole response. `model.SuggestionSources` filters and orders it and never returns nil; `buildSuggestions` passes everything through it. Never add a value of our own there.
- **`source` (deprecated) is mapped from the first source** as Mastodon's `REST::SuggestionSerializer` does: featured is `staff`, friends_of_friends and similar_to_recently_followed are `past_interactions`, the rest `global`. Mastodon sends null for no source, which older clients cannot decode, so an empty `sources` sends `global`.
- **A publication's pick is sent as `featured`** (`SuggestionCandidate.WireSources`), the nearest of Mastodon's values to a person's hand-picked list, so `sources` is never empty (Mastodon never sends one empty) and `source` is `staff`. Which publications picked it travels in the `emissary` extension, present only when needed: `{"recommended_by": [Account, ...at most 5], "reason": "Recommended by The Slow Hour"}`. Clients that do not know the key ignore it.
- **`sources` is empty in exactly one case: an interest-only suggestion, which only a client that opts in receives.** An account suggested only because it features hashtags the User follows has no Mastodon value, and inventing one could fail a strict client's whole response. So `GET /api/v2/suggestions` returns such accounts only with `include_interests=true` (Emissary's own parameter, sent by Qwerty's apps; `true`, `1`, or `on`), as `"sources": []` (an empty enum list decodes everywhere), `"source": "global"`, and `"emissary": {"interests": ["Writing", ...], "reason": "Based on your interest in #Writing"}`. A candidate that also has a Mastodon source, or a publication's pick, keeps its sources and only gains `emissary.interests` (the publication still names the reason). Without the parameter the service reads no interest and `suggestionsForClient` drops any that reached the handler, so the answer is byte-for-byte what it was before interests (`TestBuildSuggestions_InterestsNotRequested`); `recommended_by` and `interests` are `omitempty`, and an extension is still sent only when needed. `GET /api/v1/suggestions` never includes interests, because it has no field to say why.
- **`limit` and `offset` are Mastodon's:** `limit` defaults to 40 and caps at 80, `offset` skips that many suggestions (a negative or invalid one is 0), and past 1000 the list is empty. The service computes `offset + limit + 10` candidates, and the handler describes only `limit` of them at first, then only as many more as were dropped as bots (at most three rounds), so a page with no bots costs no remote request beyond its own accounts. A page topped up past bots can overlap the next page by those few accounts.
- **Accounts are built with the package's own helpers:** `tootUser` for a local User, and `loadRemoteAccounts` through the User's own ActivityStream client for a remote one, which falls back to an account built from the URL, so an unreachable server never fails the list. A remote account that turns out to be a bot when its actor loads is dropped, and the page is topped up from the next candidates.
- **Dismissal answers 200 `{}`** to an authorized User, as Mastodon does, even for an unknown ID; the ID is resolved with `resolveAccountURL`, only an absolute http(s) URL with a host and at most 2048 characters is recorded, and a failed write is reported, not returned.
- **Endorsements are the Recommends list.** `GET /api/v1/endorsements` (the caller's own) and `GET /api/v1/accounts/:id/endorsements` (a public local profile's; remote and private accounts endorse nobody) list only the rows shown publicly, the owner included, in the owner's order, paged by the last row's ID. A `max_id` that names no row (removed since the last page, or made up) answers an empty page, never the first page again, so a client paging to the end cannot loop.

## Polls are served by Emissary's own routes, not through toot

toot v0.11.0 declares `GetPoll` and `PostPoll_Votes` as returning `[]object.Poll`, which toot-echo would send as a JSON array; Mastodon answers one Poll. So both API fields stay nil (toot-echo skips nil handlers) and `server.go` registers `GetPollHandler` and `PostPollVotesHandler` ([polls.go](polls.go)) beside `tootecho.Register`, behind toot-echo's own `WithHost`. They keep toot-echo's pipeline by hand: CORS first, the same `Authorizer`, a scope check (`read`/`read:statuses` for GET, `write`/`write:statuses` for a vote), and a JSON answer. A GET needs no token, as on Mastodon; a vote does. Choices arrive as JSON (`{"choices":[0,2]}`, numbers or numeric strings) or as a form (`choices[]=0`), and both are read. Move these back into toot once it returns one Poll.

- **A local poll is a Stream gate (shape 2).** `loadPollStream` answers 404 for a poll the caller may not view, as if it did not exist.
- **`tootStream` draws a local poll as an anonymous viewer would; `markReacted` redraws it for the caller** (`markPolls`), with their own votes and, for its author, the counts that hidden totals keep from everyone else. Every status list that marks reactions therefore marks votes too. A remote post's poll comes from its cached Question in `applyDocumentCounts`.
- **A hidden option count is written as `null`, as Mastodon writes it, through a sentinel.** toot's `PollOption.VotesCount` is an `int`, and toot is benpate's, so `model.PollView.Toot` writes `model.PollHiddenCount` (-1) and every JSON writer here rewrites it to null ([json.go](json.go)): echo's serializer, which `server.go` installs for the whole server but which rewrites only routes under `/api/` (every other route is encoded by echo's default, unbuffered), and the streaming API's `marshalJSON`. The rewrite matches `-1` only where its value ends, so `-1.5` or `-12` is never touched. A new writer of Mastodon entities must go through one of them, or -1 reaches a client. The poll's own `votes_count` and `voters_count` are never hidden, as in Mastodon. The long-term fix is a `*int` in toot.
- **`PostStatus` accepts a poll within the limits `instance` advertises (model's `Poll*` constants)**, refuses one with media (422), and validates it before anything is saved. A poll in a direct message becomes a Question addressed to the message's participants (`service.DirectQuestion`), and only they can see or vote on it. `PutStatus` follows Mastodon: an edit that names no poll removes it, different choices start it over and delete its votes, and the same choices keep their votes and end date.
- **`PutStatus` federates the edit.** A published post is saved through `Stream.Publish` with its own state, so followers and everyone it addressed receive an `Update` of the object, with the addressing `Stream.JSONLD` derives from the post's own sharing, delivered post-commit. An unpublished post is only saved. The web edit already did this through `save-and-publish`.
