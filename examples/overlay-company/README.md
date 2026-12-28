# Harbor Lantern: a private overlay

Harbor Lantern is an invented company. This folder shows how a company keeps its own setup in its own
private repo, without a fork of Proofmill. Copy it, and nothing in it has to be shown to anyone.

| Path | What it is |
|---|---|
| `shared/factory.yaml` | The base. In real life this is a pinned checkout, for example a submodule, that the platform team owns |
| `factory.yaml` | The overlay. `extends` names the base |
| `packs/harbor-shell/` | The company's own checks for shell scripts |
| `policy/freeze.py` | The company's own gate: on a day in `policy/freeze.txt` it refuses everything but reading |

```
proofmill doctor --offline      from this folder; reads no secret and calls no server
```

## Stricter, never weaker

| An overlay may | An overlay may not |
|---|---|
| add connections, models, routes to other repos | change what the base defines, or route a repo of the base again; use an `exec:` engine in a route when the base sets `sandbox.engine.env` |
| switch a feature on | switch off a feature that is on in the base, also by default |
| add a provider to a check, or its own gate | drop or replace a provider; tune sandbox, gates, audit, tests, review or deeper checks; add a setting to any feature that the base sets up |
| lower a limit | raise a limit, also one that the base leaves at its default |
| add names to `extra_protected_classes` | remove a protected class, or give one more than `propose` |

A forbidden change stops every command with an error that names it. It is never repaired in silence.

- `extends` is a path on this machine. A base cannot extend another file.
- A path that starts with `./` belongs to the file it is written in. To keep a check of the base in a
  list, write it with the path from here: `exec:sh ../shared/check.sh`.
- A command is cut at spaces. In the command of a provider or an engine, `./` and `../` still work when
  a folder has a space in its name, as long as the way from this folder to the program has none. In an
  `exec:` secret reference they do not work then.
- An overlay cannot use a secret reference of the base at another place, for example its token for a
  server of your own. Give your own connections and programs secrets of their own. A file is
  recognised by any of its names, also through a link. A program of the overlay that opens a secret of
  the base itself is not found: read the programs of an overlay before you run them.
- A program of the base runs in the folder of the base, so `exec:sh gate.sh` there never finds a file of
  the same name here.
- The rules protect against a mistake in a review and against a hidden change. A person who can choose
  the config file can also start the factory without this one, so protect the machine as well.
- Protected classes come from the change classes that the factory knows. A name that you add takes
  effect in `autonomy`; the factory does not learn to recognise such a change from its name.
