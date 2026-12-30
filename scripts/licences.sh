#!/bin/sh
# Writes THIRD_PARTY_LICENSES.txt: the licence texts of everything that the program holds. That is Go itself,
# the Go modules of cmd/sortie on Linux and macOS, and the npm packages of the dashboard that is built in.
# Run it after a change of go.mod or web/package-lock.json, and commit the file. TestLicences finds a gap.
# It needs `npm ci --ignore-scripts` in web/ first.
set -eu
cd "$(dirname "$0")/.."
go=$(sed -n 's/^go //p' go.mod)
export LC_ALL=C GOTOOLCHAIN="go$go" # as in scripts/release.sh; a Go from a package manager may lack its licence
trap 'rm -f THIRD_PARTY_LICENSES.tmp' EXIT
texts() { # name, folder
  printf '\n================ %s\n' "$1"
  found=
  for file in "$2"/[Ll][Ii][Cc][Ee][Nn][SsCc][Ee]* "$2"/[Nn][Oo][Tt][Ii][Cc][Ee]* "$2"/COPYING*; do
    [ -f "$file" ] || continue
    found=1
    printf '\n'
    cat "$file"
  done
  [ "$found" ] || { echo "no licence text in $2" >&2; exit 1; }
}
{
  echo 'Licence texts of the software in Proofmill. scripts/licences.sh writes this file.'
  texts "Go $go" "$(go env GOROOT)"
  for os in linux darwin; do
    GOOS=$os CGO_ENABLED=0 go list -deps -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' ./cmd/sortie
  done | sort -u | while read -r path version dir; do texts "$path $version" "$dir"; done
  node -e 'for (const [p, v] of Object.entries(require("./web/package-lock.json").packages)) if (p && !v.dev && !v.optional && !v.peer) console.log(p.replace(/.*node_modules\//, ""), v.version, "web/" + p)' |
    sort -u | while read -r name version dir; do texts "$name $version" "$dir"; done
} >THIRD_PARTY_LICENSES.tmp
mv THIRD_PARTY_LICENSES.tmp THIRD_PARTY_LICENSES.txt
