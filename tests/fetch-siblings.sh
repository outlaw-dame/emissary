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

# Fetches one commit into an empty or existing git directory, retrying with backoff.
fetch_commit() {
	local dir="$1" url="$2" sha="$3" delay=2 attempt
	for attempt in 1 2 3 4; do
		if timeout 120 git -C "$dir" fetch --quiet --depth 1 "$url" "$sha"; then
			return 0
		fi
		[ "$attempt" -lt 4 ] || return 1
		echo "fetch-siblings: fetch attempt $attempt failed, retrying in ${delay}s" >&2
		sleep "$delay"
		delay=$((delay * 2))
	done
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
