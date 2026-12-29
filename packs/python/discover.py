"""Runs the tests of every project in the repo, with pytest when the image has it.

The runner is loaded before the folders of the repo can be imported, and python runs with -P, so
that no file of the repo takes its place."""
import os
import re
import subprocess
import sys
import unittest

try:
    import pytest
except ImportError:
    pytest = None

PROJECT = ("pyproject.toml", "setup.py", "setup.cfg", "pytest.ini")
OTHER = {"node_modules", "venv", "site-packages", "__pycache__", "testdata", "fixtures"}
NO_TESTS = 5  # the exit code of both runners; the count shows it


def is_test(path):
    """Whether the file has the name and the content of a test. A script such as smoke_test.py must
    not start, and what imports from its own folder needs a package around it."""
    name = os.path.basename(path)
    if not name.endswith(".py") or not (name.startswith("test") or name.endswith("_test.py")):
        return False
    with open(path, encoding="utf-8", errors="replace") as f:
        text = f.read()
    if re.search(r"^from \.", text, re.M) and not os.path.exists(os.path.join(os.path.dirname(path), "__init__.py")):
        print(path, "imports from its folder, which has no __init__.py: not run", flush=True)
        return False
    return re.search(r"TestCase|def (load_)?test", text) is not None


class Loader(unittest.TestLoader):
    def _match_path(self, path, full_path, pattern):
        return is_test(full_path)


def beside(start):
    """The folder that holds the outermost folder of tests, because its code is what they import."""
    parts = start.split(os.sep)
    at = next((i for i, p in enumerate(parts) if p in ("test", "tests")), len(parts))
    return os.sep.join(parts[:at])


def project(folder):
    while folder != "." and not any(os.path.isfile(os.path.join(folder, n)) for n in PROJECT):
        folder = os.path.dirname(folder)
    return folder


def places():
    """Every folder in which unittest has to start, with its project. unittest goes on into packages,
    but not into a folder without __init__.py."""
    out = {}
    for folder, below, names in os.walk("."):
        below[:] = sorted(d for d in below if d not in OTHER and not d.startswith("."))
        if any(is_test(os.path.join(folder, n)) for n in names if os.path.isfile(os.path.join(folder, n))):
            while folder != "." and os.path.exists(os.path.join(folder, "__init__.py")):
                folder = os.path.dirname(folder)
            out[folder] = project(beside(folder))
    return out


def run(home, starts, others):
    repo = os.getcwd()
    code = [home, os.path.join(home, "src"), *map(beside, starts)]
    code = list(dict.fromkeys(os.path.abspath(d) for d in code if os.path.isdir(d)))
    starts = [os.path.abspath(d) for d in starts]
    os.chdir(home)
    sys.path[:0] = code
    if repo not in code:
        sys.path.append(repo)
    if pytest:
        sys.exit(pytest.main(["-v", "-p", "no:cacheprovider", "-o", "addopts=", *(f"--ignore={os.path.join(repo, o)}" for o in others)]))
    unittest.main(module=None, argv=["unittest", "discover", "-v", "-s", starts[0], "-t", starts[0]], testLoader=Loader())


def main():
    found = places()
    if pytest:  # it looks for the tests of a project by itself
        homes = sorted({".", *found.values()})
        jobs = [(h, [d for d in found if found[d] == h], [o for o in homes if o != h and (h == "." or o.startswith(h + os.sep))]) for h in homes]
    else:
        jobs = [(home, [start], []) for start, home in found.items()]
    bad = 0
    for home, starts, others in jobs:
        print("==", home, *starts, flush=True)
        args = [sys.executable, "-P", os.path.abspath(__file__), home, *starts, "--", *others]
        rc = subprocess.run(args, stdin=subprocess.DEVNULL, env={**os.environ, "PYTHONDONTWRITEBYTECODE": "1"}).returncode
        if rc not in (0, NO_TESTS):
            bad = 1
    sys.exit(bad)


if __name__ == "__main__":  # a test that starts processes loads this file again
    if len(sys.argv) > 1:
        end = sys.argv.index("--")
        run(sys.argv[1], sys.argv[2:end], sys.argv[end + 1:])
    else:
        main()
