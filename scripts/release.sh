#!/bin/sh
# Builds a release into dist/: one program for each system, the chart, a list of the Go modules, and
# SHA256SUMS. The same commit gives the same bytes on every machine.
#   scripts/release.sh <version>
# With PROOFMILL_SIGNING_KEY=<private SSH key file> it also signs the list as SHA256SUMS.sig.
# It needs git 2.40 or later, and it uploads nothing. docs/factory/guides/publish.md has the steps after it.
set -eu
version=${1:?usage: scripts/release.sh <version, for example 0.1.0>}
cd "$(dirname "$0")/.."
[ -z "$(git status --porcelain)" ] || { echo "commit your changes first" >&2; exit 1; }
[ ! -e dist ] || { echo "dist exists already, move it away first" >&2; exit 1; }
for line in "version: $version" "appVersion: \"$version\""; do
  grep -qxF "$line" deploy/helm/proofmill/Chart.yaml || { echo "deploy/helm/proofmill/Chart.yaml needs the line: $line" >&2; exit 1; }
done
mkdir dist
trap 'rm -rf dist' EXIT # a failure leaves nothing behind
date=$(git show -s --format=%cI HEAD)
go=$(sed -n 's/^go //p' go.mod)
export LC_ALL=C CGO_ENABLED=0 GOFLAGS=-mod=readonly GOTOOLCHAIN="go$go"
chart=dist/proofmill-$version.tgz
git -c tar.umask=0022 -c core.autocrlf=false archive --format=tar --mtime="$date" --prefix=proofmill/ "HEAD:deploy/helm/proofmill" >"$chart.tar"
go run scripts/gzip.go <"$chart.tar" >"$chart"
rm "$chart.tar"
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
  os=${target%/*} arch=${target#*/}
  GOOS=$os GOARCH=$arch go build -trimpath -tags osusergo,netgo \
    -ldflags "-s -w -X main.Version=$version -X main.Commit=$(git rev-parse HEAD) -X main.Date=$date" \
    -o "dist/proofmill_${version}_${os}_$arch" ./cmd/sortie
done
go version -m "dist/proofmill_${version}_linux_amd64" | sed 1d >dist/modules.txt
cp LICENSE NOTICE THIRD_PARTY.md THIRD_PARTY_LICENSES.txt dist/
cd dist
if command -v sha256sum >/dev/null; then sha256sum -- * >SHA256SUMS.tmp; else shasum -a 256 -- * >SHA256SUMS.tmp; fi
grep -v ' SHA256SUMS' SHA256SUMS.tmp >SHA256SUMS
rm SHA256SUMS.tmp
if [ -n "${PROOFMILL_SIGNING_KEY:-}" ]; then
  ssh-keygen -q -Y sign -f "$PROOFMILL_SIGNING_KEY" -n proofmill-release SHA256SUMS
else
  echo "not signed: PROOFMILL_SIGNING_KEY is not set" >&2
fi
trap - EXIT
ls -l
