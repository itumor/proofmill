#!/usr/bin/env python3
"""One external provider for every port, with nothing but the standard library.

usage: all.py <port> <verb>, one JSON document in, one out. State is in ./state. The file ./break
holds "<port> <how>" and makes one port misbehave: no, contract, fail, retry, hang.
"""
import hashlib, json, os, subprocess, sys, tarfile, tempfile, time, urllib.request

port, verb = sys.argv[1], sys.argv[2]
req = json.load(sys.stdin)
inp, key = req["input"], req["idempotency_key"]
os.makedirs("state", exist_ok=True)
with open("state/calls.jsonl", "a") as f:
    f.write(json.dumps({"port": port, "verb": verb, "key": key, "env": sorted(os.environ), "home": os.listdir(os.environ["HOME"]),
                        "settings": req.get("settings", {}), "input": inp}) + "\n")
broken = open("break").read().split() if os.path.exists("break") else ["", ""]
how = broken[1] if broken[0] == port else ""
if how == "fail":
    sys.exit("boom " + os.environ.get("FORGE_TOKEN", ""))
if how == "hang":
    time.sleep(60)
if how == "retry" and not os.path.exists("state/retried"):
    open("state/retried", "w").close()
    sys.exit(10)


def out(**doc):
    if how == "contract":
        doc["surprise"] = 1
    print(json.dumps({"output": doc}))
    sys.exit(0)


def save(name, doc):
    json.dump(doc, open("state/" + name, "w"))


def load(name):
    return json.load(open("state/" + name))


def api(method, path, body=None):
    r = urllib.request.Request(req["settings"]["url"] + "/api/v1" + path, method=method, data=json.dumps(body).encode() if body else None,
                               headers={"Authorization": "token " + os.environ["FORGE_TOKEN"], "Content-Type": "application/json"})
    text = urllib.request.urlopen(r, timeout=20).read()
    return json.loads(text) if text else None


def unpacked(archive, patch=""):
    d = tempfile.mkdtemp()
    with tarfile.open(archive) as t:
        t.extractall(d)  # the router wrote it
    git = lambda *a, **k: subprocess.run(["git", "-c", "user.name=x", "-c", "user.email=x@localhost", *a], cwd=d, check=True, capture_output=True, **k).stdout
    git("init", "-q")
    git("add", "-A")
    git("commit", "-qm", "base")
    if patch:
        git("apply", "--index", "-", input=patch.encode())
    return d, git


def work():
    """The job of each port that has start, status and cancel."""
    usage = {"input_tokens": 10, "output_tokens": 1, "usd": 0.01, "measured": True}
    if port == "plan":
        if how == "no":
            return {"state": "failed", "error": "no idea"}
        return {"state": "succeeded", "usage": usage, "plan": {"scope": "Multiply", "risk_class": "code", "expected_result": "works",
                "changes": [{"repo": inp["repos"][0], "files": ["times.sh"]}], "acceptance_checks": [{"name": "unit test", "command": "sh test.sh"}]}}
    if port == "sandbox":
        d, git = unpacked(inp["source_archive"])
        tools = tempfile.mkdtemp()  # in place of the image: a gitleaks that finds nothing
        with open(tools + "/gitleaks", "w") as f:
            f.write("#!/bin/sh\nfor a; do [ \"$last\" = --report-path ] && echo '[]' > \"$a\"; last=$a; done\n")
        os.chmod(tools + "/gitleaks", 0o700)
        r = subprocess.run(inp["command"], cwd=d, capture_output=True, text=True, env=dict(os.environ, PATH=tools + ":" + os.environ["PATH"]))
        git("add", "-A")
        ok = r.returncode == 0 and how != "no"
        return {"state": "succeeded" if ok else "failed", "patch": git("diff", "--cached", "--binary", "HEAD").decode(), "usage": usage,
                "evidence": [{"name": "command", "result": "passed" if ok else "failed", "summary": "exit code %d" % r.returncode, "log": r.stdout + r.stderr}]}
    if port == "tests":
        d, _ = unpacked(inp["source_archive"], inp["patch"])
        ok = all(subprocess.run(["sh", "-c", c], cwd=d, stdout=sys.stderr).returncode == 0 for c in inp["commands"]) and how != "no"
        return {"state": "succeeded", "evidence": [{"name": "external unit test", "result": "passed" if ok else "failed", "summary": "done"}]}
    if port == "deeper_checks":
        return {"state": "succeeded", "evidence": [] if how == "no" else [{"name": "external policy", "result": "passed", "summary": "fine"}]}
    if port == "review_agent":
        return {"state": "succeeded", "verdict": "reject" if how == "no" else "approve", "model": "other/model", "usage": usage, "findings": []}


if verb == "start":
    handle = port + "-" + key
    if not os.path.exists("state/" + handle):
        save(handle, work())
    out(handle=handle)
if verb == "status":
    out(**load(inp["handle"]))
if verb == "cancel":
    out(state="cancelled")

name = port + "." + verb
if name == "intake.poll":
    t = {"key": "X-1", "title": "times.sh is wrong", "body": "3 times 4 is 12", "author": "someone", "url": "https://tracker.example.com/X-1", "labels": ["factory"]}
    if how == "no":
        t["key"] = "../../x"
    # The same event twice: one job.
    out(cursor="1", events=[] if inp.get("cursor") else [{"source_id": "42", "kind": "issue", "ticket": t}] * 2)
if name == "scheduler.acquire":
    if how == "no":
        sys.exit("no lease server")
    out(granted=True, lease="lease-" + inp["area"])
if name in ("scheduler.renew",):
    out(granted=True)
if name == "scheduler.release":
    out(released=True)
if name == "gates.authorize":
    ok = how != "no"
    out(allow=ok, reason="external rule", policy_version="company-7")
if name == "model_choice.resolve":
    out(harness="stub" if how != "no" else "unheard-of", provider="stub", model="writer")
if name == "memory.recall":
    out(lessons=[{"path": "l.md", "text": "Run sh test.sh." if how != "no" else "x" * 5000}])
if name == "audit.append":
    if how == "no":
        sys.exit("disk full")
    lines = open("state/audit").read().splitlines() if os.path.exists("state/audit") else []
    line = json.dumps(inp, sort_keys=True)
    open("state/audit", "a").write(line + "\n")
    out(seq=len(lines) + 1, hash=hashlib.sha256(line.encode()).hexdigest())
if name == "after_merge.watch":
    out(state="broken" if how == "no" else "healthy", signals=[{"kind": "external", "ok": how != "no", "detail": "looked"}])
if name == "request.open":
    if how == "no":
        sys.exit("the forge is closed")
    p = api("POST", "/repos/%s/pulls" % inp["repo"], {"base": inp["base"], "head": inp["branch"], "title": ("WIP: " if inp.get("draft") else "") + inp["title"], "body": inp["body"] + "\nopened by the external program\n"})
    out(id=str(p["number"]), url=p["html_url"], head=p["head"]["sha"])
sys.exit("unknown verb " + name)
