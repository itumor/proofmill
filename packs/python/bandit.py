"""Runs bandit on the changed Python files, also on scripts without the ending .py."""
import json, os, pathlib, subprocess, sys

def is_python(name):
    if not os.path.isfile(name):
        return False
    if name.lower().endswith((".py", ".pyw")):
        return True
    with open(name, "rb") as f:
        first = f.readline(200)
    return first.startswith(b"#!") and b"python" in first

names = [n for n in pathlib.Path(".proofmill-run/files0").read_text().split("\0") if n and is_python(n)]
if not names:
    sys.exit(0)
report = "/tmp/bandit.json"
done = subprocess.run(["bandit", "-q", "--ignore-nosec", "--exit-zero", "-ll", "-ii", "-f", "json", "-o", report, *names])
if done.returncode:
    sys.exit(3)
report = json.loads(pathlib.Path(report).read_text())
short = os.path.normpath
found = [f"{short(r['filename'])}: {r['test_id']} {' '.join(r['issue_text'].split())}" for r in report["results"]]
# A file that bandit gives up on is a finding, or else a long expression would hide the rest.
found += [f"{short(e['filename'])}: not scanned: {e['reason']}" for e in report["errors"]]
seen = {short(n) for n in report["metrics"] if n != "_totals"} | {short(e["filename"]) for e in report["errors"]}
found += [f"{short(n)}: not scanned" for n in names if short(n) not in seen]
pathlib.Path(".proofmill-run/out/findings").write_text("".join(sorted(x + "\n" for x in found)))
