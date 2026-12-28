# usage: each.sh lint|template. Works on every chart. It has no other verb.
# A chart below charts/ of another chart is rendered with that one.
verb=$1
case $verb in lint | template) ;; *) exit 3 ;; esac
out=$PWD/.proofmill-run/out
find . -path ./.proofmill-run -prune -o -name Chart.yaml -type f -print | sed 's|/[^/]*$||' | sort > /tmp/charts

part() { # whether the folder belongs to another chart
	p=$1
	while [ "$p" != . ] && [ -n "$p" ]; do
		if [ "${p##*/}" = charts ] && [ -f "${p%/*}/Chart.yaml" ]; then return 0; fi
		case $p in */*) p=${p%/*} ;; *) return 1 ;; esac
	done
	return 1
}

while IFS= read -r d; do
	! part "$d" || continue
	echo "== $d"
	set --
	for v in "$d"/ci/*-values.yaml; do [ ! -e "$v" ] || set -- "$@" "$v"; done
	ci=$#
	if [ "$verb" = lint ]; then
		[ $ci -gt 0 ] || set -- ""
		for v; do helm lint --strict ${v:+--values "$v"} "$d" || exit 1; done
		continue
	fi
	! grep -qE "^type: *[\"']?library" "$d/Chart.yaml" || continue
	key=$(printf %s "$d" | sed 's|^\./||; s|^\.$|root|; s|[^A-Za-z0-9._-]|_|g' | cut -c1-100)-$(printf %s "$d" | cksum | cut -d' ' -f1)
	i=0
	for v in "" "$@"; do
		i=$((i + 1))
		if ! helm template check ${v:+--values "$v"} "$d" > "$out/manifest-$key-$i.yaml"; then
			rm -f "$out/manifest-$key-$i.yaml"
			echo "$d: cannot be rendered with ${v:-its own values}" >> "$out/skipped"
			# A chart with ci values may need some value that has no default.
			[ -z "$v" ] && [ $ci -gt 0 ] || echo "$d: cannot be rendered with ${v:-its own values}" >> "$out/findings"
		fi
	done
done < /tmp/charts
