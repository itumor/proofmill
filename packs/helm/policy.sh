# Compares the manifests of the base with those of the change.
run=.proofmill-run
set --
for f in "$run"/out/manifest-*.yaml "$run"/base/manifest-*.yaml; do [ ! -e "$f" ] || set -- "$@" "$f"; done
[ $# -gt 0 ] || exit 0
conftest test --no-color --combine --all-namespaces --output json --policy "$run/pack/policy" "$@" "$run/approved.json" > /tmp/r 2> /tmp/err
[ $? -le 1 ] && grep -q '"filename"' /tmp/r || { cat /tmp/err /tmp/r; exit 3; }
grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/r | sed 's/^"msg": *//' >> "$run/out/findings" || true
