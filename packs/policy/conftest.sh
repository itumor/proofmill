# usage: conftest.sh <policy folder> <file with one path on each line>
# Writes one finding on each line, "file: message". A rule that does not load is an error, not a pass.
set -f
while IFS= read -r f; do
	parser=
	case ${f##*/} in [Dd]ockerfile* | [Cc]ontainerfile* | *.[Dd]ockerfile) parser='--parser dockerfile' ;; esac
	conftest test --no-color --all-namespaces --output json --policy "$1" $parser -- "$f" > /tmp/one.json 2> /tmp/err
	rc=$?
	if [ $rc -gt 1 ] || ! grep -q '"filename"' /tmp/one.json; then
		cat /tmp/err /tmp/one.json
		exit 3
	fi
	grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/one.json | sed 's/^"msg": *//' |
		while IFS= read -r msg; do printf '%s: %s\n' "${f#./}" "$msg"; done >> .proofmill-run/out/findings
done < "$2"
exit 0
