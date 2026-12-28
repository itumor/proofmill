# -P keeps a file of the repo from replacing the test runner. pytest is used when the image has it.
# Exit code 5 means that there is no test; the count shows it.
export PYTHONDONTWRITEBYTECODE=1
if python3 -P -c 'import pytest' 2>/dev/null; then
	python3 -P -m pytest -v -p no:cacheprovider -o 'pythonpath=. src' -o addopts=
	rc=$?
	[ $rc = 5 ] && exit 0
	exit $rc
fi
# unittest does not go into a folder without __init__.py by itself.
bad=0
{ echo .; find tests test -type d ! -name __pycache__ 2>/dev/null; } > /tmp/folders
while IFS= read -r d; do
	[ "$d" = . ] || { [ ! -e "$d/__init__.py" ] && ls "$d"/test*.py >/dev/null 2>&1; } || continue
	python3 -P .proofmill-run/pack/discover.py "$d" < /dev/null
	rc=$?
	[ $rc = 0 ] || [ $rc = 5 ] || bad=$rc
done < /tmp/folders
exit $bad
