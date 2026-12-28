"""Gate of Harbor Lantern: on a frozen day people can only read. It can refuse and never allow more."""
import datetime
import json
import pathlib
import sys

if sys.argv[1:] != ["authorize"]:
    sys.exit("unknown verb")
request = json.load(sys.stdin)["input"]
lines = (pathlib.Path(__file__).parent / "freeze.txt").read_text().splitlines()
# A line that is no date must stop the factory: a typing error would lift the freeze.
frozen = {datetime.date.fromisoformat(l.strip()) for l in lines if l.strip() and not l.startswith("#")}
today = datetime.datetime.now(datetime.timezone.utc).date()
allow = request["action"] == "read" or today not in frozen
print(json.dumps({"output": {
    "allow": allow,
    "reason": f"no freeze on {today}" if allow else f"{today} is a freeze day at Harbor Lantern",
    "policy_version": "harbor-lantern-1",
}}))
