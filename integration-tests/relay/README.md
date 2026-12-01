# Following a relay, end to end

[run.sh](run.sh) starts a private Emissary server built from this checkout beside a stand-in for [buzzrelay](https://github.com/astro/buzzrelay), the relay behind relay.fedi.buzz. It follows a relay actor whose only Accept is lost, and checks that the next poll sends the Follow again and that relayed posts then reach the newsfeed. It prints one `PASS` or `FAIL` line per check and exits 1 if any check fails, or 2 if the harness itself cannot run.

## Why the first Accept is lost

buzzrelay keeps a follower only after our inbox has taken its Accept. It sends that Accept once, from a background task, with a 5-second timeout and no retry, and records the follower only when the POST answers 2xx (`post_relay` in buzzrelay's `src/main.rs`). Any failed or slow delivery therefore leaves the relay with no record of the follow, while Emissary still shows it as followed. Until the fix this was permanent: a Following whose Accept never arrived was marked SUCCESS by its first poll, and nothing sent the Follow again.

## What it tests

- **1 Follow:** the relay receives the Follow at its shared inbox, the Accept is lost, and the Following has no ActivityPub method (1a, 1b).
- **2 Next poll:** the Following is aged by a day and one `PollFollowing-Record` task is stored, as the four-hourly sweep would. The relay receives the Follow again, its second Accept arrives, and the Following's method becomes `ACTIVITYPUB` (2a, 2b).
- **3 Delivery:** the relay announces a post, and the post reaches the NewsFeed (3a, 3b).
- **4 Followed hashtag:** with the domain's relay and backfill hosts pointed at the stand-in, alice follows `#Emissary` through `/@me/settings/tag-follow` (4a). The backfill puts the stand-in's tag-timeline post in her newsfeed at once (4b), the domain's `@application` actor Follows `/tag/emissary` once its signed sync task runs (4c, the first Accept lost again), and alice has no Following for the relay (4d).
- **5 Sweep:** the subscription's Follow is aged two hours and one `RelaySubscription-Sweep` task is stored; the Follow goes again with its second Accept arriving (5a), and the subscription is ACTIVE (5b).
- **6 Tag delivery:** the relay announces a post tagged `#fediverse` and `#Emissary` to the `@application` inbox (6a), and it reaches alice's newsfeed as its author's post, origin `TAG`, matched on `emissary` (6b).

Without the fix, 2a to 3b fail.

## The stand-in

[relayhelper](relayhelper/main.go) `relay` mirrors buzzrelay at commit b7f411d: `Service` actors whose inbox is their own id, a shared inbox at `/instance/{host}`, a signed GET of the follower's actor, one Accept to the follower's own inbox, and posts delivered as `Announce` with the post's URI as a string `object`, addressed only to Public, signed as `{actor}#key` over `(request-target) host date digest content-type`. It also serves the announced posts, each tagged `#fediverse` and `#Emissary`, and a Mastodon-style public tag timeline at `/api/v1/timelines/tag/{tag}` for the backfill. Its `relaytest` build tag keeps it out of `go build ./...`, `go vet ./...`, and `go test ./...`.

## Prerequisites and running

MongoDB on `mongodb://127.0.0.1:27017` as a replica set (set `RELAY_MONGO_URI` to use another; keep `?directConnection=true`), plus Go and curl.

```sh
./integration-tests/relay/run.sh
```

It takes a few minutes, most of it waiting for the server's storage poller to read the signed and stored tasks. `RELAY_KEEP=1` keeps the temporary folder with the server and relay logs.

## What it touches

One server and one relay on free ports, stopped on exit; neither contacts any other server. The databases `relaytest_<pid>_a` and `relaytest_<pid>_common`, dropped on exit, and any left by a killed run. One `mktemp` folder, removed on exit.
