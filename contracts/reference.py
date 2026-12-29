"""Writes docs/factory/config.md from factory.schema.json.

Run: python3 contracts/reference.py   (check.py fails when the file is out of date)
"""
import json, pathlib

root = pathlib.Path(__file__).resolve().parent.parent
target = root / "docs/factory/config.md"

def values(s):
    if "const" in s: return f"`{s['const']}`"
    if "enum" in s: return ", ".join(f"`{v}`" for v in s["enum"])
    if "anyOf" in s: return " or ".join(dict.fromkeys(values(x) for x in s["anyOf"]))
    if s.get("type") == "array": return "list of " + ("text" if s["items"].get("type") == "string" else "entries")
    if s.get("type") == "object": return "entries"
    if s.get("type") in ("integer", "number"):
        return ("whole number" if s["type"] == "integer" else "number") + (f", {s['minimum']} to {s['maximum']}" if "maximum" in s else f", {s['minimum']} or more" if "minimum" in s else "")
    return {"string": "text", "boolean": "`true` or `false`"}[s["type"]]

def rows(node, path=""):
    for name, s in node.get("properties", {}).items():
        need = "**required**" if name in node.get("required", []) else f"`{json.dumps(s['default']).strip(chr(34))}`" if "default" in s else ""
        yield f"| `{path}{name}` | {values(s)} | {need} | {s['description']} |"
        yield from below(s, path + name)

def below(s, path):
    if isinstance(s.get("additionalProperties"), dict): yield from rows(s["additionalProperties"], path + ".<name>.")
    if isinstance(s.get("items"), dict): yield from rows(s["items"], path + "[].")
    if s.get("type") == "object": yield from rows(s, path + ".")

def table(lines): return ["| Setting | Values | Default | Meaning |", "|---|---|---|---|", *lines, ""]

def text():
    top = json.loads((root / "factory.schema.json").read_text())["properties"]
    out = ["# Reference for factory.yaml", "",
           "Generated from `factory.schema.json` by `python3 contracts/reference.py`. Do not edit it by hand.", "",
           "A complete example is `examples/factory.example.yaml`. `proofmill doctor` checks a file and explains each problem in one sentence. `<name>` stands for a name that you choose.", ""]
    for name, s in top.items():
        out += [f"## {name}", "", s["description"], ""]
        if name == "features":
            for feature, f in s["properties"].items():
                out += [f"### {feature}", "", f["description"], "", *table(rows(f))]
        elif lines := [*below(s, "")]:
            out += table(line.replace("| `.<name>.", "| `<name>.").replace("| `[].", "| `").replace("| `.", "| `") for line in lines)
    return "\n".join(out + ["## External programs", "",
        "A feature with `exec:command` may have any other setting. The program gets the whole block, without `env`. The router itself reads three of them: `env` (variables for the program, whose values may be references to secrets), `call_timeout_s` (seconds for one call) and `timeout_s` (seconds for the whole job). `proofmill kit guide` explains how to write one.", ""])

if __name__ == "__main__":
    target.write_text(text())
