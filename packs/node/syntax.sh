# Every JavaScript and TypeScript file has to be valid. node reads no JSX, so a change of such a
# file goes to "skipped".
run=.proofmill-run
bad=0
files() { # patterns, then what to do with the files
	find . -name node_modules -prune -o -name $run -prune -o -type f \( "$1" "$2" "$3" "$4" "$5" "$6" "$7" "$8" \) -exec sh -c "$9" sh {} +
}
files -name '*.js' -o -name '*.mjs' -o -name '*.cjs' 'for f; do node --check "$f" || exit 1; done' || bad=1
files -name '*.ts' -o -name '*.mts' -o -name '*.cts' 'node .proofmill-run/pack/types.mjs "$@"' || bad=1
tr '\0' '\n' < $run/files0 | grep -E '\.([jt]sx|vue|svelte)$' | sed 's/$/: node cannot read this kind of file/' > $run/out/skipped
exit $bad
