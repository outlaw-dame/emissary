#!/usr/bin/env bash
#
# Checks out the sibling packages listed in siblings.txt, each at its pinned commit,
# so the ./tests goldens can be reproduced. Uses plain git over https and stores no
# credentials.
#
#   SIBLINGS_DIR   where to put the checkouts (default: the directory that holds the
#                  emissary checkout, which is where the tests look)
#   SIBLINGS_FILE  the pin list to read (default: siblings.txt beside this script)
#   FORCE=1        move an existing git checkout to the pinned commit. A directory
#                  that is not a git checkout is never touched.
#
# Every line is validated before anything is fetched, so a bad pin list changes nothing.

set -euo pipefail

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
list="${SIBLINGS_FILE:-$script_dir/siblings.txt}"
target="${SIBLINGS_DIR:-$script_dir/../..}"

# Never prompt for credentials, and only ever speak https.
export GIT_TERMINAL_PROMPT=0
export GIT_ALLOW_PROTOCOL=https

fail() {
	echo "fetch-siblings: $*" >&2
	exit 1
}

[ -f "$list" ] || fail "cannot read $list"

names=()
urls=()
shas=()

line_number=0
while IFS= read -r line || [ -n "$line" ]; do
	line_number=$((line_number + 1))

	# Strip a trailing carriage return, then skip blank lines and comments
	line="${line%$'\r'}"
	if [[ "$line" =~ ^[[:space:]]*(#.*)?$ ]]; then
		continue
	fi

	# Exactly three whitespace separated fields
	read -r name url sha extra <<<"$line"
	where="$list:$line_number"
	[ -z "${extra:-}" ] || fail "$where: expected 3 fields (name url sha)"
	[ -n "${sha:-}" ] || fail "$where: expected 3 fields (name url sha)"

	[[ "$name" =~ ^[a-z]+$ ]] || fail "$where: name must be lowercase letters"
	[[ "$url" =~ ^https://github\.com/([A-Za-z0-9_.-]+)/([A-Za-z0-9_.-]+)\.git$ ]] || fail "$where: url must be https://github.com/<owner>/<repo>.git"
	[ "${BASH_REMATCH[1]}" != "." ] && [ "${BASH_REMATCH[1]}" != ".." ] || fail "$where: bad owner in url"
	[ "${BASH_REMATCH[2]}" != "." ] && [ "${BASH_REMATCH[2]}" != ".." ] || fail "$where: bad repo in url"
	[[ "$sha" =~ ^[0-9a-f]{40}$ ]] || fail "$where: sha must be 40 lowercase hex characters"

	for seen in ${names[@]+"${names[@]}"}; do
		[ "$seen" != "$name" ] || fail "$where: duplicate name $name"
	done

	names+=("$name")
	urls+=("$url")
	shas+=("$sha")
done <"$list"

[ "${#names[@]}" -gt 0 ] || fail "$list lists no packages"

mkdir -p "$target"
target="$(cd "$target" && pwd)"

head_of() {
	git -C "$1" rev-parse --verify --quiet HEAD 2>/dev/null || true
}

# retryable reads what a failed `git fetch` printed and says whether trying again could help. Only a network
# fault, a timeout, or a 5xx answer from the server can pass on a second try. A ref the server does not have,
# a 404, a refused login, or anything this does not recognize cannot, so it fails at once instead of costing
# three more waits.
retryable() {
	local status="$1" errors="$2"

	# `timeout` ends a hung fetch with 124
	[ "$status" -ne 124 ] || return 0

	# Checked first: these never get better, whatever else the message says
	if grep -Eiq "couldn't find remote ref|not our ref|unadvertised object|returned error: (400|401|403|404)|repository not found|authentication failed|could not read username|invalid (sha|object)|bad object" <<<"$errors"; then
		return 1
	fi

	grep -Eiq "returned error: 5[0-9][0-9]|could not resolve host|couldn't resolve host|failed to connect|connection (timed out|reset|refused)|operation timed out|timed out|early eof|unexpected disconnect|rpc failed|remote end hung up|ssl_connect|tls|temporary failure|network is unreachable|empty reply" <<<"$errors"
}

# Fetches one commit into an empty or existing git directory. A network fault or a 5xx is retried with
# backoff; anything else fails on the first try. FETCH_SIBLINGS_DELAY is the first wait in seconds (default 2),
# which the tests set to 0.
fetch_commit() {
	local dir="$1" url="$2" sha="$3" delay="${FETCH_SIBLINGS_DELAY:-2}" attempt status errors_file
	[[ "$delay" =~ ^[0-9]+$ ]] || fail "FETCH_SIBLINGS_DELAY must be a whole number of seconds"

	errors_file="$(mktemp)"

	for attempt in 1 2 3 4; do
		status=0
		timeout 60 git -C "$dir" fetch --quiet --depth 1 "$url" "$sha" 2>"$errors_file" || status=$?

		if [ "$status" -eq 0 ]; then
			rm -f "$errors_file"
			return 0
		fi

		cat "$errors_file" >&2

		if ! retryable "$status" "$(cat "$errors_file")"; then
			echo "fetch-siblings: this failure cannot pass on a retry" >&2
			break
		fi

		[ "$attempt" -lt 4 ] || break
		echo "fetch-siblings: fetch attempt $attempt failed, retrying in ${delay}s" >&2
		sleep "$delay"
		delay=$((delay * 2))
	done

	rm -f "$errors_file"
	return 1
}

tmp=""
trap '[ -z "$tmp" ] || rm -rf "$tmp"' EXIT

for i in "${!names[@]}"; do
	name="${names[$i]}"
	url="${urls[$i]}"
	sha="${shas[$i]}"
	dir="$target/$name"

	if [ -e "$dir" ] || [ -L "$dir" ]; then
		[ -d "$dir/.git" ] && [ ! -L "$dir" ] || fail "$dir exists and is not a git checkout; move it away first"

		if [ "$(head_of "$dir")" = "$sha" ]; then
			echo "$name: already at $sha"
			continue
		fi

		[ "${FORCE:-}" = "1" ] || fail "$dir is not at $sha; rerun with FORCE=1 to move it"

		echo "$name: moving to $sha"
		fetch_commit "$dir" "$url" "$sha" || fail "$name: could not fetch $sha"
		git -C "$dir" checkout --quiet --force --detach "$sha"
		[ "$(head_of "$dir")" = "$sha" ] || fail "$name: checkout did not land on $sha"
		continue
	fi

	echo "$name: fetching $sha"
	tmp="$(mktemp -d "$target/.$name.XXXXXX")"
	git init --quiet "$tmp"
	fetch_commit "$tmp" "$url" "$sha" || fail "$name: could not fetch $sha"
	git -C "$tmp" checkout --quiet --detach "$sha"
	[ "$(head_of "$tmp")" = "$sha" ] || fail "$name: checkout did not land on $sha"
	mv "$tmp" "$dir"
	tmp=""
done

echo "siblings are at their pins in $target"
