# usage: conftest.sh <policy folder> <file with one path on each line>
# Writes one finding on each line. A rule that does not load is an error, not a pass.
set -f
while IFS= read -r f; do
	conftest test --no-color --all-namespaces --output json --policy "$1" -- "$f" > /tmp/one.json 2> /tmp/err
	rc=$?
	if [ $rc -gt 1 ] || ! grep -q '"filename"' /tmp/one.json; then
		cat /tmp/err /tmp/one.json
		exit 3
	fi
	grep -oE '"msg": *"([^"\\]|\\.)*"' /tmp/one.json | sed "s|^\"msg\": *||" >> .proofmill-run/out/findings
done < "$2"
exit 0
