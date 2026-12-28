#!/bin/sh
# Runs the proofs of the core patch in docs/factory/judge without a change to the working tree.
# usage: sh e2e/judge/core.sh [arguments for go test]
set -e
cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'find "$tmp" -type f -delete; find "$tmp" -depth -type d -delete' EXIT
for patch in docs/factory/judge/core-changes-main.patch docs/factory/judge/core-changes.patch; do
	! git apply --check "$patch" 2> /dev/null || break # the first one is for main with the hook for external engines
done
json=
for f in $(git apply --numstat "$patch" | cut -f3); do
	mkdir -p "$tmp/$(dirname "$f")"
	cp "$f" "$tmp/$f"
	json="$json${json:+,}\"$PWD/$f\":\"$tmp/$f\""
done
(cd "$tmp" && GIT_CEILING_DIRECTORIES="$tmp/.." git apply "$OLDPWD/$patch")
echo "{\"Replace\":{$json}}" > "$tmp/overlay.json"
go test -count=1 -overlay "$tmp/overlay.json" -tags judgecore "$@" ./e2e/judge
