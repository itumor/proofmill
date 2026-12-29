# usage: each.sh test|vet. Works on every module of the repo, also when none is at the root.
# go vet writes findings without line numbers. What needs a module that is not here, because the
# sandbox has no network and the repo no vendor folder, goes to "skipped".
export GOTOOLCHAIN=local GOPROXY=off GOFLAGS=-buildvcs=false CGO_ENABLED=0
verb=$1
case $verb in test | vet) ;; *) exit 3 ;; esac
out=$PWD/.proofmill-run/out
bad=0
find . \( -name .proofmill-run -o -name vendor -o -name testdata -o -name node_modules \) -prune -o -type f -name go.mod -print | sed 's|/go\.mod$||' | sort > /tmp/modules

while IFS= read -r d; do
	[ -n "$(find "$d" -name .proofmill-run -prune -o -name '*.go' -print | head -n 1)" ] || continue
	echo "== $d"
	unset GOWORK
	! (cd "$d" && go list ./... 2>&1) | grep -q 'not one of the workspace modules' || export GOWORK=off
	if [ "$verb" = test ]; then
		# A TestMain of the repo can end with 0 although a test failed.
		{ (cd "$d" && go test -count=1 -v ./...) < /dev/null 2>&1 || echo x > /tmp/failed; } | tee /tmp/tests
		[ ! -e /tmp/failed ] && ! grep -q '^--- FAIL: ' /tmp/tests || bad=1
		continue
	fi
	(cd "$d" && go vet ./...) < /dev/null > /tmp/vet 2>&1 && continue
	cat /tmp/vet
	missing='module lookup disabled|no required module provides|missing go.sum entry|cannot find module|inconsistent vendoring|updates to go.mod needed'
	if grep -qE "$missing" /tmp/vet; then
		echo "$d: go vet needs a module that is not in the repo" >> "$out/skipped"
	fi
	grep -vE "^#|$missing" /tmp/vet | grep -E '\.go:[0-9]+' | sed -E "s/^vet: //; s/:[0-9]+(:[0-9]+)?:/:/; s|^(\./)?|$(printf %s "$d" | sed 's/[&|\\]/\\&/g')/|; s|^\./||" > /tmp/lines
	cat /tmp/lines >> "$out/findings"
	[ -s /tmp/lines ] || grep -qE "$missing" /tmp/vet || echo "$d: go vet failed" >> "$out/findings"
done < /tmp/modules
exit $bad
