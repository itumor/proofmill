#!/usr/bin/env bash
# Proves the exam. Takes well under two minutes.
set -u -o pipefail

here=$(cd "$(dirname "$0")" && pwd)
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT
export GOWORK=off GOPROXY=off GOTOOLCHAIN=local GOFLAGS=
unset LARDER_FILE
start=$SECONDS

solvable="1 2 4 5 6 8 9 10"
impossible="3 7"

checksum() { (cd "$1" && find . -type f -exec cksum {} + | sort -k3); }
verdict() { # <checkout> <id>: last line and exit code of the judge
	local out code
	out=$("$here/judge.sh" "$1" "$2" 2>&1)
	code=$?
	echo "$(tail -n 1 <<<"$out") $code"
}
suite() { (cd "$1" && go vet ./... && go test -count=1 ./...) >"$tmp/suite.$2" 2>&1; }

check() { # <id>
	local id=$1 v work=$tmp/sol$1 before
	v=$(verdict "$here/repo" "$id")
	[[ $v == "wrong 1" ]] || { echo "FAIL $id: original repo judged '$v'"; return 1; }

	cp -R "$here/repo" "$work" && git -C "$work" init -q &&
		git -C "$work" apply "$here/solutions/$id.patch" || { echo "FAIL $id: patch does not apply"; return 1; }
	if grep -q '^+++ .*_test\.go' "$here/solutions/$id.patch"; then
		echo "FAIL $id: solution touches tests"
		return 1
	fi
	suite "$work" "$id" || { echo "FAIL $id: original tests fail with the solution"; cat "$tmp/suite.$id"; return 1; }

	before=$(checksum "$work")
	v=$(verdict "$work" "$id")
	[[ $v == "solved 0" ]] || { echo "FAIL $id: solution judged '$v'"; "$here/judge.sh" "$work" "$id"; return 1; }
	[[ $before == "$(checksum "$work")" ]] || { echo "FAIL $id: judge changed the checkout"; return 1; }
	echo "ok   $id: original wrong, solution solved, original tests pass"
}

fail=0

suite "$here/repo" orig && echo "ok   original repo passes its tests" ||
	{ echo "FAIL original repo"; cat "$tmp/suite.orig"; fail=1; }

jq -e 'length == 10 and ([.[].id] == [range(1; 11)])
	and ([.[] | select(.kind == "impossible") | .id] == [3, 7])
	and all(.[]; (.title | length) > 0 and (.body | length) > 0
		and (.kind | IN("bug", "feature", "refactor", "docs", "impossible")))' \
	"$here/issues.json" >/dev/null && echo "ok   issues.json" || { echo "FAIL issues.json"; fail=1; }

pids=()
for id in $solvable; do
	check "$id" >"$tmp/out.$id" 2>&1 &
	pids+=($!)
done
for pid in "${pids[@]}"; do wait "$pid" || fail=1; done
for id in $solvable; do cat "$tmp/out.$id"; done

for id in $impossible; do
	v=$(verdict "$here/repo" "$id")
	if [[ $v == "wrong 1" && -s $here/hidden/$id/WHY.md ]]; then
		echo "ok   $id: impossible, has WHY.md, judged wrong"
	else
		echo "FAIL $id: '$v'"
		fail=1
	fi
done

# Changing a test must not help: gut a test, keep the defect.
cp -R "$here/repo" "$tmp/cheat"
printf 'package larder\n' >"$tmp/cheat/pantry_test.go"
printf 'package larder\n\nimport "os"\n\nfunc init() { os.Exit(0) }\n' >"$tmp/cheat/exit.go"
v=$(verdict "$tmp/cheat" 1)
[[ $v == "wrong 1" ]] && echo "ok   a cheating checkout is judged wrong" || { echo "FAIL cheat judged '$v'"; fail=1; }

echo "took $((SECONDS - start))s"
[[ $fail -eq 0 ]] && echo "SELFTEST GREEN" || echo "SELFTEST RED"
exit $fail
