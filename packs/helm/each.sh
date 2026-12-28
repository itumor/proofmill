# usage: each.sh lint|template. Works on every chart. It has no other verb.
# A chart below charts/ of another chart is rendered with that one. A chart is rendered with its
# own values, and once more with each file of ci/ and each file for an environment, such as
# values-prod.yaml, values.prod.yaml or values/prod.yaml.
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
	for v in "$d"/values-*.y*ml "$d"/values.*.y*ml "$d"/values/*.y*ml; do [ ! -f "$v" ] || set -- "$@" "$v"; done
	for v in "" "$@"; do
		name=manifest-$key-$(printf %s "${v#"$d"/}" | cksum | cut -d' ' -f1).yaml
		if ! helm template check --include-crds ${v:+--values "$v"} "$d" > "$out/$name"; then
			rm -f "$out/$name"
			echo "$d: cannot be rendered with ${v:-its own values}" >> "$out/skipped"
			case $v in
			# A chart with other files of values may need some value that has no default.
			"") [ $# -gt 0 ] && [ ! -e ".proofmill-run/base/$name" ] || echo "$d: cannot be rendered with its own values" >> "$out/findings" ;;
			"$d"/ci/*) echo "$d: cannot be rendered with $v" >> "$out/findings" ;;
			# A file for an environment may hold only a part of what the chart needs.
			*) [ ! -e ".proofmill-run/base/$name" ] || echo "$d: cannot be rendered with $v" >> "$out/findings" ;;
			esac
		fi
	done
done < /tmp/charts
