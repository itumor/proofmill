# usage: conftest.sh <policy folder> <file with one path on each line>
# Writes one finding on each line, "file: message". Rules that do not load end it with 4. A file
# that cannot be read, such as a template, goes to "skipped" and does not hide the files after it.
set -f
out=.proofmill-run/out
one() { conftest test --no-color --all-namespaces --output json --policy "$@" > /tmp/one.json 2> /tmp/err; [ $? -le 1 ] && grep -q '"filename"' /tmp/one.json; }

echo '{}' > /tmp/empty.json
one "$1" /tmp/empty.json || { cat /tmp/err /tmp/one.json; exit 4; }
while IFS= read -r f; do
	parser=
	case ${f##*/} in [Dd]ockerfile* | [Cc]ontainerfile* | *.[Dd]ockerfile) parser='--parser dockerfile' ;; esac
	if ! one "$1" $parser -- "$f"; then
		cat /tmp/err /tmp/one.json
		echo "${f#./}: cannot be read" >> "$out/skipped"
		continue
	fi
	grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/one.json | sed 's/^"msg": *//' |
		while IFS= read -r msg; do printf '%s: %s\n' "${f#./}" "$msg"; done >> "$out/findings"
done < "$2"
exit 0
