#!/usr/bin/env bash
# End-to-end test of following a buzzrelay-style relay whose first Accept is lost.  See README.md.
set -euo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO="$(cd "$HERE/../.." && pwd)"

# Everything this run creates is named after its PID, so cleanup can never touch anything else
RUN_ID="$$"
DB_PREFIX="relaytest_${RUN_ID}_"
DB_A="${DB_PREFIX}a"
DB_COMMON="${DB_PREFIX}common"
MONGO_URI="${RELAY_MONGO_URI:-mongodb://127.0.0.1:27017/?directConnection=true}"
export RELAY_MONGO_URI="$MONGO_URI"

WORK="$(mktemp -d "${TMPDIR:-/tmp}/relaytest.XXXXXX")"
HELPER="$WORK/relayhelper"
SERVER_PID=""
RELAY_PID=""
FAILED=0

cleanup() {
	local status=$?
	set +e
	for pid in "$SERVER_PID" "$RELAY_PID"; do
		[[ -n "$pid" ]] && kill "$pid" 2>/dev/null
	done
	if [[ -x "$HELPER" ]]; then
		for db in "$DB_A" "$DB_COMMON"; do "$HELPER" drop-db "$db" 2>/dev/null; done
	fi
	if [[ "$status" -ne 0 ]]; then
		echo
		echo "---- relay log ----"
		tail -20 "$WORK/relay.log" 2>/dev/null
	fi
	if [[ "${RELAY_KEEP:-}" == "1" ]]; then echo "Kept $WORK (RELAY_KEEP=1)"; else rm -rf "$WORK"; fi
	exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

log() { printf '  .. %s\n' "$*"; }
die() { echo "ERROR: $*" >&2; exit 2; }
check() {
	local name="$1" evidence="$2"
	shift 2
	if "$@"; then printf 'PASS  %-30s %s\n' "$name" "$evidence"; else printf 'FAIL  %-30s %s\n' "$name" "$evidence"; FAILED=$((FAILED + 1)); fi
}

command -v curl >/dev/null || die "curl is required"
echo "Building the server and helper from $REPO"
(cd "$REPO" && go build -o "$WORK/emissary" .) || die "server build failed"
(cd "$REPO" && go build -tags relaytest -o "$HELPER" ./integration-tests/relay/relayhelper) || die "helper build failed"
"$HELPER" list-dbs relaytest_ >/dev/null 2>&1 || die "MongoDB is not reachable at $MONGO_URI (see README.md)"

# Drop databases left by an earlier run that was killed before its trap could fire
for db in $("$HELPER" list-dbs relaytest_); do
	pid="${db#relaytest_}"
	pid="${pid%%_*}"
	if [[ "$pid" =~ ^[0-9]+$ ]] && ! kill -0 "$pid" 2>/dev/null; then "$HELPER" drop-db "$db"; fi
done

# Emissary is "localhost" and the relay is "127.0.0.1": two local names, so neither edits /etc/hosts
PORT="$("$HELPER" freeport)"
RELAY_PORT="$("$HELPER" freeport)"
A="http://localhost:$PORT"
RELAY="http://127.0.0.1:$RELAY_PORT"
TAG="fediverse"
ACTOR="$RELAY/tag/$TAG"
mkdir -p "$WORK/files"

cat >"$WORK/config.json" <<JSON
{
	"domains": [
		{"domainId": "000000000000000000000a01", "label": "Relay test", "hostname": "localhost",
		 "connectString": "$MONGO_URI", "databaseName": "$DB_A", "smtp": {},
		 "owner": {"displayName": "Alice", "username": "alice", "emailAddress": "alice@example.com"},
		 "masterKey": "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", "createOwner": true}
	],
	"templates": [{"adapter": "EMBED", "location": "templates"}],
	"attachmentOriginals": {"adapter": "FILE", "location": "$WORK/files/attachments"},
	"attachmentCache": {"adapter": "FILE", "location": "$WORK/files/cache"},
	"exportCache": {"adapter": "FILE", "location": "$WORK/files/exports"},
	"certificates": {"adapter": "FILE", "location": "$WORK/files/certificates"},
	"activityPubCache": {"connectString": "$MONGO_URI", "database": "$DB_COMMON"},
	"adminEmail": "", "httpPort": $PORT, "httpsPort": 0, "debugLevel": "Info",
	"loggers": [{"type": "console"}], "clientIpStrategy": "REMOTE-ADDR", "allowPrivateIPs": true
}
JSON

echo "Starting a private server on port $PORT and a relay on port $RELAY_PORT"
(cd "$WORK" && exec "$WORK/emissary" --config "file://$WORK/config.json" >"$WORK/server.log" 2>&1) &
SERVER_PID=$!
("$HELPER" relay "127.0.0.1:$RELAY_PORT" lose-first-accept >"$WORK/relay.log" 2>&1) &
RELAY_PID=$!

JAR="$WORK/alice.cookies"
for _ in $(seq 1 120); do
	kill -0 "$SERVER_PID" 2>/dev/null || die "the test server exited during startup"
	code=$(curl -s -m 10 -o /dev/null -w '%{http_code}' -c "$JAR" -b "$JAR" --data-urlencode username=alice --data-urlencode password=demo "$A/signin" || true)
	[[ "$code" == "204" ]] && break
	sleep 0.5
done
[[ "$code" == "204" ]] || die "could not sign in as alice"
log "signed in as alice@localhost"

# relay_state prints "follows-received accepts-attempted followers-recorded" for the tag actor
relay_state() { curl -s -m 10 "$RELAY/control/state/$TAG"; }

# wait_state EXPECTED SECONDS polls the relay's state until it reads EXPECTED, then prints what it read
wait_state() {
	local got=""
	for _ in $(seq 1 $(($2 * 2))); do
		got="$(relay_state)"
		[[ "$got" == "$1" ]] && break
		sleep 0.5
	done
	echo "$got"
}

#############################################
# 1. Follow the relay; its only Accept is lost
#############################################

code=$(curl -s -m 30 -o /dev/null -w '%{http_code}' -b "$JAR" --data-urlencode "url=$ACTOR" "$A/@me/intent/follow")
[[ "$code" == "200" ]] || die "following $ACTOR returned HTTP $code"

STATE="$(wait_state "1 1 0" 30)"
check "1a relay got the Follow" "relay state: $STATE (follows accepts followers)" test "$STATE" == "1 1 0"

sleep 2
read -r FOLLOWING_ID USER_ID STATUS METHOD <<<"$("$HELPER" following "$DB_A" "$ACTOR")"
check "1b no Accept was recorded" "status=$STATUS method=${METHOD:-<none>}" test "$METHOD" != "ACTIVITYPUB"

#############################################
# 2. A day later, the next poll of the Following
#############################################

"$HELPER" age-following "$DB_A" "$ACTOR"
"$HELPER" enqueue-poll "$DB_COMMON" localhost "$USER_ID" "$FOLLOWING_ID"
log "queued the next scheduled poll of $FOLLOWING_ID"

# The server reads stored tasks about once a minute
STATE="$(wait_state "2 2 1" 120)"
check "2a the Follow was sent again" "relay state: $STATE (want 2 2 1)" test "$STATE" == "2 2 1"

for _ in $(seq 1 20); do
	read -r _ _ STATUS METHOD <<<"$("$HELPER" following "$DB_A" "$ACTOR")"
	[[ "$METHOD" == "ACTIVITYPUB" ]] && break
	sleep 0.5
done
check "2b the second Accept was recorded" "status=$STATUS method=${METHOD:-<none>}" test "$METHOD" == "ACTIVITYPUB"

#############################################
# 3. The relay delivers a post
#############################################

DELIVERY="$(curl -s -m 30 "$RELAY/control/relay/$TAG/1" | tr '\n' ' ')"
POST="$RELAY/origin/notes/1"
check "3a relay delivered the Announce" "$DELIVERY" grep -q ' 200' <<<"$DELIVERY"
check "3b post reached the newsfeed" "$POST" "$HELPER" wait-newsfeed "$DB_A" "$POST" 15

#############################################
# 4. Alice follows the hashtag #emissary
#############################################

# The domain subscribes through the stand-in, and backfills from its tag timeline, so nothing here
# reaches a real relay or server
TAG2="emissary"
ACTOR2="$RELAY/tag/$TAG2"
"$HELPER" set-domain-data "$DB_A" tagRelayHost "127.0.0.1:$RELAY_PORT"
"$HELPER" set-domain-data "$DB_A" tagBackfillHosts "127.0.0.1:$RELAY_PORT"
sleep 2

code=$(curl -s -m 30 -o /dev/null -w '%{http_code}' -b "$JAR" --data-urlencode "tag=#Emissary" "$A/@me/settings/tag-follow")
check "4a followed #$TAG2" "HTTP $code" test "$code" == "200"

BACKFILL="$RELAY/origin/notes/backfill-$TAG2"
check "4b backfill reached the newsfeed" "$BACKFILL" "$HELPER" wait-newsfeed "$DB_A" "$BACKFILL" 30

# The sync task is signed, so it waits for the server's storage poller
STATE="$(curl -s -m 10 "$RELAY/control/state/$TAG2")"
for _ in $(seq 1 240); do
	STATE="$(curl -s -m 10 "$RELAY/control/state/$TAG2")"
	[[ "$STATE" == "1 1 0" ]] && break
	sleep 0.5
done
check "4c the domain followed $ACTOR2" "relay state: $STATE (its first Accept is lost)" test "$STATE" == "1 1 0"

COUNT="$("$HELPER" count-following "$DB_A" "$ACTOR2")"
check "4d no Following for the relay" "followings of $ACTOR2: $COUNT" test "$COUNT" == "0"

#############################################
# 5. The sweep sends the unaccepted Follow again
#############################################

"$HELPER" age-relay-subscription "$DB_A" "$TAG2"
"$HELPER" enqueue-task "$DB_COMMON" RelaySubscription-Sweep localhost

for _ in $(seq 1 240); do
	STATE="$(curl -s -m 10 "$RELAY/control/state/$TAG2")"
	[[ "$STATE" == "2 2 1" ]] && break
	sleep 0.5
done
check "5a the Follow was sent again" "relay state: $STATE (want 2 2 1)" test "$STATE" == "2 2 1"

for _ in $(seq 1 20); do
	SUBSCRIPTION="$("$HELPER" relay-subscription "$DB_A" "$TAG2")"
	[[ "$SUBSCRIPTION" == ACTIVE* ]] && break
	sleep 0.5
done
check "5b the subscription is active" "$SUBSCRIPTION" test "${SUBSCRIPTION%% *}" == "ACTIVE"

#############################################
# 6. The relay delivers a post tagged #emissary
#############################################

DELIVERY="$(curl -s -m 30 "$RELAY/control/relay/$TAG2/2" | tr '\n' ' ')"
POST2="$RELAY/origin/notes/2"
check "6a relay delivered the Announce" "$DELIVERY" grep -q '@application/inbox 200' <<<"$DELIVERY"

ITEM="$("$HELPER" wait-tag-item "$DB_A" "$POST2" 120 || true)"
check "6b post reached the newsfeed via #$TAG2" "$ITEM" grep -q "^TAG $RELAY/origin/author .*\[$TAG2\]" <<<"$ITEM"

echo
if [[ "$FAILED" -gt 0 ]]; then
	echo "$FAILED check(s) failed"
	exit 1
fi
echo "All checks passed"
