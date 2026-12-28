# -P keeps a file of the repo from replacing the test runner. pytest is used when the image has it.
export PYTHONDONTWRITEBYTECODE=1
if python3 -P -c 'import pytest' 2>/dev/null; then
	exec python3 -P -m pytest -v -p no:cacheprovider -o pythonpath=. -o addopts=
fi
python3 -P -m unittest discover -v
rc=$?
[ $rc = 5 ] && exit 0 # no test found; the count shows it
exit $rc
