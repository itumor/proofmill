# Compares the plans of the base with the plans of the change.
run=.proofmill-run
set --
for f in "$run"/out/plan-*.json "$run"/out/unplanned-*.json "$run"/base/plan-*.json; do [ ! -e "$f" ] || set -- "$@" "$f"; done
[ $# -gt 0 ] || exit 0
conftest test --no-color --combine --all-namespaces --output json --policy "$run/pack/policy" "$@" "$run/approved.json" > /tmp/r 2> /tmp/err
[ $? -le 1 ] && grep -q '"filename"' /tmp/r || { cat /tmp/err /tmp/r; exit 3; }
grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/r | sed 's/^"msg": *//' >> "$run/out/findings" || true
