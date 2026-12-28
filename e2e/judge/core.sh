#!/bin/sh
# Runs the proofs of docs/factory/judge/core-changes.patch without a change to the working tree.
# usage: sh e2e/judge/core.sh [arguments for go test]
set -e
cd "$(dirname "$0")/../.."
tmp=$(mktemp -d)
trap 'find "$tmp" -type f -delete; find "$tmp" -depth -type d -delete' EXIT
patch=docs/factory/judge/core-changes.patch
json=
for f in $(git apply --numstat "$patch" | cut -f3); do
	mkdir -p "$tmp/$(dirname "$f")"
	cp "$f" "$tmp/$f"
	json="$json${json:+,}\"$PWD/$f\":\"$tmp/$f\""
done
(cd "$tmp" && GIT_CEILING_DIRECTORIES="$tmp/.." git apply "$OLDPWD/$patch")
echo "{\"Replace\":{$json}}" > "$tmp/overlay.json"
go test -count=1 -overlay "$tmp/overlay.json" -tags judgecore "$@" ./e2e/judge
