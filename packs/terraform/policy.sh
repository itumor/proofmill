# Compares the plan of the base with the plan of the change.
run=.proofmill-run
for f in "$run"/out/plan-*.json; do
	[ -e "$f" ] || exit 0
	cat "$f"
done > /dev/null
set -- "$run"/out/plan-*.json
for f in "$run"/base/plan-*.json; do [ ! -e "$f" ] || set -- "$@" "$f"; done
conftest test --no-color --combine --all-namespaces --output json --policy "$run/pack/policy" "$@" > /tmp/r 2> /tmp/err
[ $? -le 1 ] && grep -q '"filename"' /tmp/r || { cat /tmp/err /tmp/r; exit 3; }
grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/r | sed 's/^"msg": *//' > "$run/out/findings" || true
