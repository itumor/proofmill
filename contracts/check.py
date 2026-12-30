"""Checks contracts/*.json, factory.schema.json and the paths that a doc names, with controls that must be rejected.

Run: python3 contracts/check.py             (needs jsonschema and pyyaml)
     python3 contracts/check.py docs-refs   (only the paths in the doc; needs nothing else)
"""
import copy, json, pathlib, re, sys

here = pathlib.Path(__file__).resolve().parent
refs_doc = "docs/factory/judge/README.md"
refs_text = (here.parent / refs_doc).read_text(encoding="utf-8")

def missing_refs(doc, text):
    """Returns a line `doc: path` for each repo path in the inline code of text that does not exist.

    A path whose first part is not at the root of this repo is an example from another repo and does not count.
    """
    root = here.parent
    top = {p.name for p in root.iterdir()}
    missing, fenced = [], False
    for line in text.splitlines():
        if line.lstrip().startswith("```"):
            fenced = not fenced
            continue
        if fenced:
            continue
        for ref in re.findall(r"`([^`]+)`", line):
            if "/" not in ref or ref.startswith("/") or re.search(r"[\s*{}<>~]", ref):
                continue
            if ref.split("/")[0] in top and not (root / ref).exists() and f"{doc}: {ref}" not in missing:
                missing.append(f"{doc}: {ref}")
    return missing

missing = missing_refs(refs_doc, refs_text)
if missing:
    print(*missing, sep="\n")
    sys.exit(1)
if sys.argv[1:] == ["docs-refs"]:
    print(f"ok: every repo path in {refs_doc} exists")
    sys.exit()

import reference
import yaml
from jsonschema import Draft202012Validator as V

class Yaml12(yaml.SafeLoader):
    """PyYAML follows YAML 1.1, where the key `on` means true. YAML 1.2 only has true and false."""
Yaml12.yaml_implicit_resolvers = {c: [(tag, rx) for tag, rx in r if tag != "tag:yaml.org,2002:bool"] for c, r in yaml.SafeLoader.yaml_implicit_resolvers.items()}
Yaml12.add_implicit_resolver("tag:yaml.org,2002:bool", re.compile("^(true|false)$"), list("tf"))

def once(pairs):
    """Refuses an object with the same name twice. JSON would keep the last one and say nothing."""
    names = [name for name, _ in pairs]
    if twice := sorted({name for name in names if names.count(name) > 1}):
        raise ValueError(f"the same name twice in one object: {', '.join(twice)}")
    return dict(pairs)

def parse(text): return json.loads(text, object_pairs_hook=once)

def load(p):
    try:
        return parse(p.read_text())
    except ValueError as err:
        sys.exit(f"{p.name}: {err}")

contracts = {p.stem: load(p) for p in here.glob("*.json")}
ports = {k: v for k, v in contracts.items() if k not in ("envelope", "decision")}  # these two are no port
config = load(here.parent / "factory.schema.json")
example = yaml.load((here.parent / "examples/factory.example.yaml").read_text(), Loader=Yaml12)

def ok(schema, doc): return V(schema).is_valid(doc)
def side(port, name): return {**ports[port]["$defs"][name]}
def changed(path, value):
    doc = copy.deepcopy(example); node = doc
    for key in path[:-1]: node = node[key]
    node[path[-1]] = value
    return doc

for doc in [*contracts.values(), config]:
    V.check_schema(doc)
for name, doc in ports.items():
    assert set(doc["$defs"]) == {f"{v}.{d}" for v in doc["x-verbs"] for d in ("in", "out")}, name
assert sorted(p["x-feature"] for p in ports.values()) == list(range(1, 14))
# Settings of the planner, of a command, of the steps of a release and of the router. They are no port, so they have no contract.
no_port = {"clarify", "detect", "rollout", "after_labels", "breaker", "incidents"}
assert set(config["properties"]["features"]["properties"]) == set(ports) | no_port

try:
    parse('{"properties": {"limits": {"additionalProperties": false}, "limits": {}}}')
except ValueError as err:
    assert "limits" in str(err), err
else:
    raise AssertionError("accepted: a schema that names a setting twice")

assert ok(config, example), list(V(config).iter_errors(example))
assert ok(config, changed(["features", "clarify"], {"on": True}))
assert ok(config, changed(["features", "after_labels"], {"on": True}))
assert ok(config, changed(["features", "breaker"], {"on": False, "window_minutes": 30, "failed_jobs": 3, "broken_mains": 1}))
assert ok(config, changed(["features", "incidents"], {"on": True, "source": "https://alerts.example.com/api/v2/alerts"}))
rejected = {
    "literal secret": changed(["connections", "gh", "token"], "ghp_FAKEFAKEFAKE"),
    "unknown autonomy level": changed(["routes", 0, "autonomy"], "yolo"),
    "close_ticket as a word": changed(["routes", 0, "close_ticket"], "never"),
    "unknown feature": changed(["features", "teleport"], {"on": True}),
    "unknown setting of clarify": changed(["features", "clarify"], {"on": True, "provider": "builtin"}),
    "provider of after_labels": changed(["features", "after_labels"], {"on": True, "provider": "builtin"}),
    "unknown setting of breaker": changed(["features", "breaker"], {"on": False, "failed_jobz": 3}),
    "incidents without a source": changed(["features", "incidents"], {"on": True}),
    "missing token": changed(["connections", "gh"], {"type": "github"}),
    "literal password of the panel": changed(["panel"], {"login": {"password": "hunter2-hunter2"}}),
    "zero parallel": changed(["limits", "parallel"], 0),
}
for why, doc in rejected.items():
    assert not ok(config, doc), f"accepted: {why}"

plan = {"scope": "s", "changes": [{"repo": "a/b", "files": ["x.go"]}], "risk_class": "code",
        "acceptance_checks": [{"name": "unit", "command": "go test ./..."}], "expected_result": "green"}
plan_schema = side("plan", "status.out")["properties"]["plan"]
assert ok(plan_schema, plan)
assert not ok(plan_schema, {**plan, "acceptance_checks": []}), "accepted: plan without checks"

review = {"ticket": {"key": "1", "title": "t", "body": "", "author": "a", "url": "u"}, "diff": "d", "model_role": "reviewer", "writer_model": "w"}
assert ok(side("review_agent", "start.in"), review)
assert not ok(side("review_agent", "start.in"), {**review, "writer_reasoning": "trust me"}), "accepted: writer's reasoning"

run = {"image": "i", "source_archive": "s.tar", "plan": plan, "command": ["true"], "limits": {"cpu": 1, "memory_mb": 512, "timeout_s": 60, "usd": 1}}
assert ok(side("sandbox", "start.in"), run)
assert ok(side("sandbox", "start.in"), {**run, "limits": {**run["limits"], "usd": "none"}})
assert not ok(side("sandbox", "start.in"), {**run, "limits": {**run["limits"], "usd": "all"}}), "accepted: an amount that is no number"
assert not ok(side("sandbox", "start.in"), {**run, "env": {"GITHUB_TOKEN": "x"}}), "accepted: credential in sandbox input"
assert missing_refs(refs_doc, refs_text + "\n`factory/no-such-file.go`\n") == [f"{refs_doc}: factory/no-such-file.go"], "accepted: a doc that names a missing path"
assert reference.target.read_text() == reference.text(), "docs/factory/config.md is out of date: run python3 contracts/reference.py"
print(f"ok: {len(ports)} ports, {len(rejected) + 6} controls rejected")
