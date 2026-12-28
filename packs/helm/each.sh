# usage: each.sh lint|template. Works on every chart. It has no other verb.
VERB=$1
case $VERB in lint | template) ;; *) exit 3 ;; esac
run=$PWD/.proofmill-run
find . -name .proofmill-run -prune -o -name charts -prune -o -name Chart.yaml -type f -print | sed 's|/[^/]*$||' | sort > /tmp/charts
n=0
while IFS= read -r d; do
	n=$((n + 1))
	echo "== $d"
	set --
	for v in "$d"/ci/*-values.yaml; do [ ! -e "$v" ] || set -- "$@" "$v"; done
	[ $# -gt 0 ] || set -- ""
	i=0
	for v; do
		i=$((i + 1))
		if [ "$VERB" = lint ]; then
			helm lint --strict ${v:+--values "$v"} "$d" || exit 1
		else
			helm template check ${v:+--values "$v"} "$d" > "$run/out/manifest-$n-$i.yaml" || exit 3
		fi
	done
done < /tmp/charts
