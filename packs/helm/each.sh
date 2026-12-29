# usage: each.sh lint|template. Works on every chart. It has no other verb.
# A chart below charts/ of another chart is rendered with that one. A chart is rendered with its
# own values, and once more with each file of ci/ and each file for an environment, such as
# values-prod.yaml, prod.yaml or env/prod.yaml. The folders of environments may also be at the root
# of the repo when it has one chart. A changed file of values that no chart takes is "skipped".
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

while IFS= read -r d; do part "$d" || echo "$d"; done < /tmp/charts > /tmp/tops
: > /tmp/taken

while IFS= read -r d; do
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
	for v in "$d"/*.y*ml; do
		case ${v##*/} in Chart.yaml | values.yaml | requirements.yaml) continue ;; esac
		[ ! -f "$v" ] || set -- "$@" "$v"
	done
	top=
	[ "$d" = . ] || [ "$(wc -l < /tmp/tops)" -ne 1 ] || top=.
	for at in "$d" $top; do
		for e in values env envs environments; do
			for v in "$at/$e"/*.y*ml "$at/$e"/*/*.y*ml; do [ ! -f "$v" ] || set -- "$@" "$v"; done
		done
	done
	for v in "" "$@"; do
		echo "$v" >> /tmp/taken
		name=manifest-$key-$(printf %s "${v#"$d"/}" | cksum | cut -d' ' -f1).yaml
		if ! helm template check --include-crds ${v:+--values "$v"} "$d" > "$out/$name"; then
			rm -f "$out/$name"
			case $v in
			"" | "$d"/ci/*) echo "$d: cannot be rendered with ${v:-its own values}" >> "$out/skipped" ;;
			# Another YAML file beside the chart may hold no values at all.
			*) ! tr '\0' '\n' < .proofmill-run/files0 | grep -qxF -- "$v" || echo "$d: cannot be rendered with $v" >> "$out/skipped" ;;
			esac
			case $v in
			# A chart with other files of values may need some value that has no default.
			"") [ $# -gt 0 ] && [ ! -e ".proofmill-run/base/$name" ] || echo "$d: cannot be rendered with its own values" >> "$out/findings" ;;
			"$d"/ci/*) echo "$d: cannot be rendered with $v" >> "$out/findings" ;;
			# A file for an environment may hold only a part of what the chart needs.
			*) [ ! -e ".proofmill-run/base/$name" ] || echo "$d: cannot be rendered with $v" >> "$out/findings" ;;
			esac
		fi
	done
done < /tmp/tops
[ "$verb" = template ] || exit 0

tr '\0' '\n' < .proofmill-run/files0 | grep -v '/templates/' | grep -E '(^|/)([^/]*values[^/]*|(env|envs|environments|values)/.*)\.ya?ml$' | while IFS= read -r v; do
	[ "${v##*/}" = values.yaml ] && [ -f "${v%/*}/Chart.yaml" ] || grep -qxF -- "$v" /tmp/taken || echo "$v: no chart is rendered with it" >> "$out/skipped"
done
exit 0
