#!/usr/bin/env python3
"""deeper_checks provider: fail when the patch adds a TODO without a ticket number."""
import json
import os
import re
import sys

STATE = os.path.join(os.getcwd(), ".todo-check")
TODO = re.compile(r"\bTODO\b")
TICKETED = re.compile(r"TODO\([A-Z][A-Z0-9_]*-\d+\)")
HANDLE = re.compile(r"[A-Za-z0-9_-][A-Za-z0-9_.-]*")


def added_lines(patch):
    for line in patch.splitlines():
        if line.startswith("+") and not line.startswith("+++"):
            yield line[1:]


def check(patch):
    bad = []
    for text in added_lines(patch):
        if TODO.search(text) and TODO.search(TICKETED.sub("", text)):
            bad.append(text.strip())
    if bad:
        return {"name": "todo-ticket", "result": "failed",
                "summary": "patch adds TODO without ticket: " + bad[0][:120]}
    return {"name": "todo-ticket", "result": "passed",
            "summary": "no TODO without ticket added"}


def state_path(handle):
    if not HANDLE.fullmatch(handle or ""):
        sys.stderr.write("unknown handle\n")
        sys.exit(3)
    path = os.path.join(STATE, handle + ".json")
    if not os.path.exists(path):
        sys.stderr.write("unknown handle " + handle + "\n")
        sys.exit(3)
    return path


def load(handle):
    with open(state_path(handle)) as f:
        return json.load(f)


def main():
    verb = sys.argv[1] if len(sys.argv) > 1 else ""
    req = json.load(sys.stdin)
    os.makedirs(STATE, exist_ok=True)
    if verb == "start":
        key = req["idempotency_key"]
        path = os.path.join(STATE, key + ".json")
        if not os.path.exists(path):
            record = {"state": "succeeded",
                      "evidence": [check(req["input"]["patch"])]}
            with open(path, "w") as f:
                json.dump(record, f)
        print(json.dumps({"output": {"handle": key}}))
    elif verb == "status":
        rec = load(req["input"]["handle"])
        print(json.dumps({"output": rec}))
    elif verb == "cancel":
        rec = load(req["input"]["handle"])
        if rec["state"] == "running":
            rec["state"] = "cancelled"
            with open(state_path(req["input"]["handle"]), "w") as f:
                json.dump(rec, f)
        print(json.dumps({"output": {"state": rec["state"]}}))
    else:
        sys.stderr.write("unknown verb " + verb + "\n")
        sys.exit(2)


if __name__ == "__main__":
    main()
