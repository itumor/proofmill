#!/bin/sh
# Builds the panel, fills it with invented jobs and takes a picture of every page.
# Usage, in the top folder of the repo: sh docs/factory/design/look.sh <folder for the pictures>
# ONLY=jobs,setup takes just these pages. It needs playwright in $HOME/shots, see README.md.
set -eu
out=${1:?name a folder for the pictures}
work=$(mktemp -d)
pid=
trap '[ -z "$pid" ] || kill "$pid"; rm -rf "$work"' EXIT
go run ./factory/web/sample "$work/sample"
go build -o "$work/proofmill" ./cmd/sortie
"$work/proofmill" --config "$work/sample/factory.yaml" --data "$work/sample/data" panel --local --listen 127.0.0.1:"${PORT:-8499}" 2> "$work/panel.txt" &
pid=$!
link=
for _ in 1 2 3 4 5 6 7 8 9 10; do
  link=$(grep -o 'http://127[^ ]*enter[^ ]*' "$work/panel.txt" || true)
  [ -n "$link" ] && break
  sleep 1
done
[ -n "$link" ] || { cat "$work/panel.txt"; exit 1; }
NODE_PATH="${SHOTS:-$HOME/shots}/node_modules" node docs/factory/design/shots.mjs "$link" "$out"
