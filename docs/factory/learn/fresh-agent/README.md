# A fresh agent adds a provider

A new agent got one task: add a provider in Python for the port `deeper_checks` that refuses a `TODO`
without a ticket number. It had no knowledge of this repo.

**What it could see.** It worked through `docker exec` in one container: `python:3.12-slim`, network
`none`, no mounts, not privileged, no credential in the environment. We had put two files in it:
`/usr/local/bin/proofmill` and `/work/guide.md`, which is the output of `proofmill kit guide`.

**What was not enforced.** The agent ran on the host and had a shell there. That it used only
`docker exec` is what it reports and was told to do; nothing blocked the host. It reports no use of
host files or source code.

**Result.** `todo_check.py` in this folder is its program, unchanged. `proofmill kit check` accepts it.
We then ran it on five inputs that the agent never saw:

| Added line | Expected | Got |
|---|---|---|
| `TODO fix me` | failed | failed |
| `TODO(AB-1) ok, TODO not ok` | failed | failed |
| `todos = 1` | passed | passed |
| `TODO old`, as context and not added | passed | passed |
| `TODO(ABC-9): later` | passed | passed |

**What it found unclear.** Where the handle is in the input of `status`, what `patch` and `checks_ref`
hold, what `cancel` returns for finished work, what `builtin` means, and that `factory.yaml` comes
first. The guide now says all of this. The changed guide was not given to another fresh agent.
