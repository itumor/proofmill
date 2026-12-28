# Compares the manifests of the base with those of the change.
run=.proofmill-run
set -- "$run"/out/manifest-*.yaml
[ -e "$1" ] || exit 0
for f in "$run"/base/manifest-*.yaml; do [ ! -e "$f" ] || set -- "$@" "$f"; done
conftest test --no-color --combine --all-namespaces --output json --policy "$run/pack/policy" "$@" > /tmp/r 2> /tmp/err
[ $? -le 1 ] && grep -q '"filename"' /tmp/r || { cat /tmp/err /tmp/r; exit 3; }
grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/r | sed 's/^"msg": *//' > "$run/out/findings" || true
